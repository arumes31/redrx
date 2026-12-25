package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/arumes31/redrx/internal/geo"
	"github.com/arumes31/redrx/internal/ratelimit"
	"github.com/arumes31/redrx/internal/session"
	"github.com/arumes31/redrx/internal/store"
)

type ctxKey int

const (
	ctxSession ctxKey = iota
	ctxUser
	ctxRoute
)

// handlerFunc is a handler that receives the resolved session and user.
type handlerFunc func(http.ResponseWriter, *http.Request)

// wrap attaches session loading and CSRF verification to a handler.
func (s *Server) wrap(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := s.sessions.Load(r)

		var user *store.User
		if sess.UserID != 0 {
			u, err := s.db.UserByID(r.Context(), sess.UserID)
			switch {
			case err == nil && u.SessionEpoch != sess.Epoch:
				// The user revoked their sessions (log out everywhere, or a
				// 2FA change) after this cookie was issued.
				sess.Logout()
			case err == nil && sess.SID == "":
				// Issued before sessions carried an id, so a logout could never
				// have revoked it. Make the holder log in again.
				sess.Logout()
			case err == nil:
				revoked, rerr := s.db.SessionRevoked(r.Context(), sess.SID)
				switch {
				case rerr != nil:
					// Fail closed: treat the request as anonymous, but keep the
					// cookie, since the session may well still be valid.
					s.log.Error("check session revocation", "error", rerr)
				case revoked:
					// Ended by an ordinary logout; this is a retained copy.
					sess.Logout()
				default:
					user = u
				}
			case errors.Is(err, store.ErrNotFound):
				// The account was deleted out from under the cookie.
				sess.Logout()
			default:
				s.log.Error("load session user", "error", err)
			}
		}

		// Pages rendered for an account hold its links, tokens and settings; keep
		// them out of browser history and shared caches. Handlers that serve
		// public bytes (the QR image) set their own value afterwards.
		if user != nil {
			w.Header().Set("Cache-Control", "no-store")
		}

		ctx := context.WithValue(r.Context(), ctxSession, sess)
		ctx = context.WithValue(ctx, ctxUser, user)
		r = r.WithContext(ctx)

		// Cap the request body before anything parses it. ParseMultipartForm's
		// argument is only the in-memory threshold — everything beyond it spills
		// to temp files with no ceiling — and the CSRF check below is the first
		// thing to read the body, so the limit has to be installed here.
		if isStateChanging(r.Method) && r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadSize)
		}

		if isStateChanging(r.Method) && !s.checkCSRF(r, sess) {
			s.sessions.Save(w, sess)
			s.renderError(w, r, http.StatusForbidden)
			return
		}

		// The session must be written before the handler sends a body, since
		// headers cannot be set afterwards.
		sw := &sessionWriter{ResponseWriter: w, save: func(w http.ResponseWriter) {
			s.sessions.Save(w, sess)
		}}
		h(sw, r)
		sw.flushSession()
	})
}

// limit applies a rate-limit rule set on top of wrap.
func (s *Server) limit(scope string, rules ratelimit.Rules, h handlerFunc) http.Handler {
	inner := s.wrap(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client := rateLimitClient(s.geo.ClientIP(r))
		if res := s.limiter.Allow(r.Context(), scope, client, rules); !res.Allowed {
			s.metrics.rateLimited.WithLabelValues(scope).Inc()
			s.renderRateLimited(w, r, res.RetryAfter)
			return
		}
		inner.ServeHTTP(w, r)
	})
}

// rateLimitClient maps an address to the client its requests are counted for. An
// IPv6 customer usually holds a whole /64, so the /64 counts as one client.
func rateLimitClient(addr string) string {
	ip := net.ParseIP(addr)
	if ip == nil || ip.To4() != nil {
		return addr
	}
	return ip.Mask(net.CIDRMask(64, 128)).String()
}

// requireLogin rejects anonymous callers, redirecting browsers to the login
// page with a `next` parameter.
func (s *Server) requireLogin(h handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userFrom(r) == nil {
			sess := sessionFrom(r)
			sess.AddFlash("info", "Please log in to access this page.")
			next := url.QueryEscape(r.URL.RequestURI())
			http.Redirect(w, r, "/login?next="+next, http.StatusSeeOther)
			return
		}
		h(w, r)
	}
}

func sessionFrom(r *http.Request) *session.Session {
	if v, ok := r.Context().Value(ctxSession).(*session.Session); ok {
		return v
	}
	return &session.Session{}
}

func userFrom(r *http.Request) *store.User {
	if v, ok := r.Context().Value(ctxUser).(*store.User); ok {
		return v
	}
	return nil
}

func isStateChanging(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// checkCSRF validates the token on state-changing requests. The API is exempt
// because it authenticates with a header key rather than a cookie, so it is not
// reachable by a cross-site form post.
func (s *Server) checkCSRF(r *http.Request, sess *session.Session) bool {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	token := r.Header.Get("X-CSRFToken")
	if token == "" {
		token = r.Header.Get("X-CSRF-Token")
	}
	if token == "" {
		// Parsing here is safe: handlers call ParseForm again and it is
		// idempotent, and multipart bodies are handled by the handler itself.
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			_ = r.ParseForm()
			token = r.PostFormValue("csrf_token")
		} else if err := r.ParseMultipartForm(s.cfg.MaxUploadSize); err == nil {
			token = r.PostFormValue("csrf_token")
		}
	}
	return sess.ValidCSRF(token)
}

// sessionWriter writes the session cookie exactly once, immediately before the
// first byte of the response body.
type sessionWriter struct {
	http.ResponseWriter
	save    func(http.ResponseWriter)
	written bool
}

func (w *sessionWriter) flushSession() {
	if !w.written {
		w.written = true
		w.save(w.ResponseWriter)
	}
}

func (w *sessionWriter) WriteHeader(status int) {
	w.flushSession()
	w.ResponseWriter.WriteHeader(status)
}

func (w *sessionWriter) Write(b []byte) (int, error) {
	w.flushSession()
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *sessionWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// proxyHeaders applies X-Forwarded-* from a trusted reverse proxy, replacing
// the ProxyFix middleware the previous deployment used.
func (s *Server) proxyHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only believe forwarding headers from a configured proxy. Applied
		// unconditionally, they let any client choose its own RemoteAddr — and
		// since that address is the rate-limit key, rotating the header defeats
		// every limit, including the one protecting login from brute force.
		if !s.cfg.IsTrustedProxy(r.RemoteAddr) {
			next.ServeHTTP(w, r)
			return
		}

		// Mark the request so lower layers know the forwarding headers on it
		// came from a proxy we configured, not from the client.
		r = r.WithContext(geo.WithTrustedProxy(r.Context()))

		// Resolve the visitor from the whole chain rather than one entry; see
		// Config.ClientIPFromForwarded for why the rightmost is wrong behind
		// Cloudflare.
		// Join repeated headers: a proxy may add its own line below the client's.
		client := s.cfg.ClientIPFromForwarded(
			s.geo.ClientIP(r),
			strings.Join(r.Header.Values("X-Forwarded-For"), ","),
			r.Header.Get("CF-Connecting-IP"),
		)
		if client != "" {
			if _, port, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				r.RemoteAddr = net.JoinHostPort(client, port)
			} else {
				r.RemoteAddr = client
			}
		}
		if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
			r.URL.Scheme = strings.TrimSpace(strings.Split(proto, ",")[0])
		}
		if host := r.Header.Get("X-Forwarded-Host"); host != "" {
			r.Host = strings.TrimSpace(strings.Split(host, ",")[0])
		}
		next.ServeHTTP(w, r)
	})
}

// securityHeaders sets the same headers the previous after_request hook did.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// script-src and style-src are stated independently rather than inherited
		// from a permissive default-src, so 'unsafe-inline' no longer leaks to
		// fetch/connect and the rest. 'unsafe-eval' is dropped — nothing here
		// uses eval(). 'unsafe-inline' stays on script-src because the templates
		// still carry inline <script> blocks (the stats charts inject templated
		// data) and onclick handlers; removing it needs those migrated to
		// external files first, which is a separate, larger change.
		h.Set("Content-Security-Policy",
			"default-src 'self'; "+
				"script-src 'self' 'unsafe-inline'; "+
				"style-src 'self' 'unsafe-inline'; "+
				"font-src 'self'; "+
				"img-src 'self' data:; "+
				"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self';")
		// HSTS only outside debug: dev serves plain HTTP on localhost, and a
		// max-age header there would pin localhost to HTTPS in the browser for a
		// year. Production terminates TLS at the proxy in front of this.
		if !s.cfg.Debug {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// Nothing here uses these device features, so no embedded or injected
		// script may either.
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		next.ServeHTTP(w, r)
	})
}

// canonicalDomain redirects requests that arrive on a non-canonical host, so
// links always resolve under BASE_DOMAIN.
func (s *Server) canonicalDomain(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := s.cfg.CanonicalHost()
		host := r.Host

		// Probes and scrapes address the pod or container directly, so their
		// Host is never canonical. Redirecting them means kubelet sees a 301,
		// treats anything under 400 as success, and never reaches handleHealth
		// — liveness passes unconditionally even with the database down.
		if r.URL.Path == "/health" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}

		// Exact matches, not prefixes: "localhost.attacker.com" starts with
		// "localhost".
		if s.cfg.Debug || base == "" || host == base ||
			isLoopbackHost(host) {
			next.ServeHTTP(w, r)
			return
		}

		// Only the path and query carry over; anything that could inject a host
		// is dropped so this cannot become an open redirect.
		target := &url.URL{Scheme: "https", Host: base, Path: r.URL.Path, RawQuery: r.URL.RawQuery}
		http.Redirect(w, r, target.String(), http.StatusMovedPermanently)
	})
}

// isLoopbackHost reports whether a Host header addresses this machine. It
// matches exactly, with or without a port, so a registered domain that merely
// begins with "localhost" does not slip through.
func isLoopbackHost(host string) bool {
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		name = host
	}
	switch strings.ToLower(name) {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	return false
}

// instrument records request counts and latency.
func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		// The short-code router runs handlers on a *copy* of the request made by
		// WithContext, so a label it stored in that copy's context would never
		// be visible here. Passing a pointer through the context means both
		// requests share the same cell and the label survives the copy.
		label := &routeName{}
		r = r.WithContext(context.WithValue(r.Context(), ctxRoute, label))

		// Deferred, so a panicking request is still counted. recoverPanics sits
		// outside this middleware, so without the defer the one class of failure
		// most worth alerting on is the one missing from the metrics.
		defer func() {
			route := routeLabel(r, label)
			method := methodLabel(r.Method)
			s.metrics.requests.WithLabelValues(method, route, statusClass(rec.status)).Inc()
			s.metrics.duration.WithLabelValues(method, route).Observe(time.Since(start).Seconds())
		}()

		next.ServeHTTP(rec, r)
	})
}

// recoverPanics turns a panic into a 500 instead of a dropped connection.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec) // a handler breaking off its response; net/http closes the connection
				}
				s.log.Error("panic serving request", "path", r.URL.Path, "panic", rec)
				s.renderError(w, r, http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if !r.written {
		r.status = status
		r.written = true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.written = true
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// routeLabel keeps metric cardinality bounded by reporting the matched pattern
// rather than the raw path, which contains user-chosen short codes.
// routeName is the shared cell the short-code router writes its label into.
type routeName struct{ value string }

func routeLabel(r *http.Request, label *routeName) string {
	// The short-code router names its own routes, since its requests all match
	// the catch-all pattern and would otherwise all report as "/".
	if label != nil && label.value != "" {
		return label.value
	}
	if p := r.Pattern; p != "" {
		return p
	}
	return "other"
}

// methodLabel maps the request method onto a fixed set. Any token is a valid
// method, and each distinct label value is a collector child retained for the
// life of the process, so the raw method would let clients grow memory and
// scrape size without bound.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	}
	return "OTHER"
}

func statusClass(status int) string {
	switch {
	case status < 200:
		return "1xx"
	case status < 300:
		return "2xx"
	case status < 400:
		return "3xx"
	case status < 500:
		return "4xx"
	default:
		return "5xx"
	}
}
