package web

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/arumes31/redrx/internal/qr"
	"github.com/arumes31/redrx/internal/ratelimit"
	"github.com/arumes31/redrx/internal/security"
	"github.com/arumes31/redrx/internal/session"
	"github.com/arumes31/redrx/internal/shortcode"
	"github.com/arumes31/redrx/internal/store"
	"github.com/google/uuid"
)

const dashboardPageSize = 10

// dummyPasswordHash is verified against when a login names an account that does
// not exist, so the response takes the same time either way. It is a real
// scrypt hash of a random string; no password matches it.
const dummyPasswordHash = "scrypt:32768:8:1$XmQ2yTnBd7pKwLr4$" +
	"7c1a3f2b9d8e4c6a5b0f2d1e8a7c4b3d6e9f0a2c5b8d1e4f7a0c3b6d9e2f5a8c" +
	"1b4d7e0a3c6f9b2e5d8a1c4f7b0e3d6a9c2f5b8e1d4a7c0f3b6e9d2a5c8f1b4e"

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	data := s.newPageData(r)
	data.Data["form"] = newShortenForm(s.cfg.ShortCodeLength, s.cfg.ExpiryHours, s.cfg.DefaultQRColor, s.cfg.DefaultQRBG)
	s.addAnonymousProof(r, data)
	s.render(w, r, http.StatusOK, "index.html", data)
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	user := userFrom(r)

	if s.cfg.DisableAnonymousCreate && user == nil {
		sess.AddFlash("warning", "Please log in to shorten URLs.")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if err := r.ParseMultipartForm(s.cfg.MaxUploadSize); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		sess.AddFlash("danger", "Could not read the submitted form.")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	form := bindShortenForm(r)
	in, ok := form.Validate(s.cfg.ShortCodeLength, user != nil)

	data := s.newPageData(r)
	data.Data["form"] = form
	renderIndex := func() {
		s.addAnonymousProof(r, data)
		s.render(w, r, http.StatusOK, "index.html", data)
	}

	if !ok {
		renderIndex()
		return
	}
	if form.Draft && user == nil {
		form.Errors.add("draft", "Please log in to save draft links.")
		renderIndex()
		return
	}
	if !s.verifyAnonymousProof(r) {
		form.Errors.add("proof_of_work", "Browser verification expired or failed. Please try again.")
		renderIndex()
		return
	}

	if !s.acceptableURL(in.LongURL) {
		sess.AddFlash("danger", "That destination URL is blocked for safety reasons.")
		data.Flashes = sess.TakeFlashes()
		renderIndex()
		return
	}
	for _, t := range in.RotateTargets {
		if !s.acceptableURL(t) {
			form.Errors.add("rotate_targets", "One or more rotate target URLs are blocked or invalid.")
			renderIndex()
			return
		}
	}
	if in.IOSTargetURL != "" && !s.acceptableURL(in.IOSTargetURL) {
		form.Errors.add("ios_target_url", "iOS target URL is blocked or invalid.")
		renderIndex()
		return
	}
	if in.AndroidTargetURL != "" && !s.acceptableURL(in.AndroidTargetURL) {
		form.Errors.add("android_target_url", "Android target URL is blocked or invalid.")
		renderIndex()
		return
	}

	// An empty expiry field means "not specified", not "never". Without this,
	// clearing the box produced a nil ExpiresAt and so a permanent link — which
	// is exactly what the "Please log in to create permanent links" check on the
	// explicit 0 exists to prevent. The default window counts from a future
	// start, so a scheduled link is not born already expired.
	if in.ExpiresAt == nil && !in.ExpiryNever && s.cfg.ExpiryHours > 0 {
		base := nowUTC()
		if in.StartAt != nil && in.StartAt.After(base) {
			base = *in.StartAt
		}
		expires := base.Add(time.Duration(s.cfg.ExpiryHours) * time.Hour)
		in.ExpiresAt = &expires
	}

	code, err := s.resolveShortCode(r, user, in.CustomCode, in.CodeLength)
	if err != nil {
		if errors.Is(err, errCodeTaken) {
			form.Errors.add("custom_code", "Code '"+in.CustomCode+"' is already taken.")
			renderIndex()
			return
		}
		s.log.Error("allocate short code", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}

	link := &store.URL{
		ShortCode:        code,
		LongURL:          in.LongURL,
		RotateTargets:    in.RotateTargets,
		IOSTargetURL:     in.IOSTargetURL,
		AndroidTargetURL: in.AndroidTargetURL,
		PreviewMode:      in.PreviewMode,
		StatsEnabled:     in.StatsEnabled,
		IsEnabled:        !in.Draft,
		IsDraft:          in.Draft,
		// Remember the chosen colours so /{code}/qr serves the same QR the
		// creator previewed, rather than one in the instance defaults.
		QRColor:      form.QRColor,
		QRBackground: form.QRBg,
		ExpiresAt:    in.ExpiresAt,
		StartAt:      in.StartAt,
		EndAt:        in.EndAt,
	}
	if user != nil {
		link.UserID = &user.ID
	}
	if in.Password != "" {
		hash, err := security.GeneratePasswordHash(in.Password)
		if err != nil {
			s.log.Error("hash link password", "error", err)
			s.renderError(w, r, http.StatusInternalServerError)
			return
		}
		link.PasswordHash = hash
	}

	if err := s.db.CreateURL(r.Context(), link); err != nil {
		// The availability check above can be raced by a concurrent request;
		// the unique index decides, and the loser sees the ordinary "taken"
		// field error rather than a 500.
		if store.IsUniqueViolation(err) {
			form.Errors.add("custom_code", "Code '"+code+"' is already taken.")
			renderIndex()
			return
		}
		s.log.Error("create link", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	s.metrics.shortened.Inc()
	if link.IsDraft {
		sess.AddFlash("success", "Draft link saved. Publish it from your dashboard when it is ready.")
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}

	shortURL := s.cfg.ShortURL(code)
	qrPayload, err := s.renderQRForForm(r, shortURL, form)
	if err != nil {
		s.log.Warn("render qr code", "error", err)
	}

	sess.AddFlash("success", "URL Shortened Successfully!")

	data = s.newPageData(r)
	data.Data["form"] = newShortenForm(s.cfg.ShortCodeLength, s.cfg.ExpiryHours, s.cfg.DefaultQRColor, s.cfg.DefaultQRBG)
	data.Data["short_url"] = shortURL
	data.Data["short_code"] = code
	data.Data["qr_data"] = qrPayload
	data.Data["stats_url"] = shortURL + "/stats"
	s.addAnonymousProof(r, data)
	s.render(w, r, http.StatusOK, "index.html", data)
}

// renderQRForForm builds the inline QR preview, applying the submitted colours
// and optional logo upload.
func (s *Server) renderQRForForm(r *http.Request, shortURL string, form *ShortenForm) (string, error) {
	opts := qr.Options{Foreground: form.QRColor, Background: form.QRBg}

	if file, header, err := r.FormFile("logo_file"); err == nil {
		defer file.Close()
		if header.Size <= s.cfg.MaxUploadSize {
			buf := make([]byte, header.Size)
			if _, err := io_ReadFull(file, buf); err == nil {
				if img, err := qr.DecodeLogo(buf); err == nil {
					opts.Logo = img
				} else {
					s.log.Debug("uploaded logo could not be decoded", "error", err)
				}
			}
		}
	}

	return qr.DataURLPayload(shortURL, opts)
}

// maxURLLen bounds a destination accepted for storage. The request body cap is
// 1 MB, which would otherwise be the only limit on a URL that is then rendered
// on every dashboard, stats and preview page.
const maxURLLen = 4096

// acceptableURL is the creation-time check for a destination. Beyond the
// blocklist it refuses oversized URLs and ones carrying credentials, whose
// "https://bank.example@evil.example/" shape exists to mislead whoever reads
// the preview page. Links stored earlier are not re-judged on these when they
// redirect.
func (s *Server) acceptableURL(target string) bool {
	if len(target) > maxURLLen {
		return false
	}
	if u, err := url.Parse(strings.TrimSpace(target)); err != nil || u.User != nil {
		return false
	}
	return s.safety.IsSafeURL(target)
}

var errCodeTaken = errors.New("short code already taken")

// resolveShortCode returns the custom code when user, nil for a visitor, may have
// it. Without a custom code it generates one that was never used.
func (s *Server) resolveShortCode(r *http.Request, user *store.User, custom string, length int) (string, error) {
	if custom != "" {
		var userID int64
		if user != nil {
			userID = user.ID
		}
		taken, err := s.db.ShortCodeTaken(r.Context(), custom, userID)
		if err != nil {
			return "", err
		}
		if taken {
			return "", errCodeTaken
		}
		return custom, nil
	}
	return shortcode.GenerateUnique(length, func(code string) (bool, error) {
		return s.db.ShortCodeTaken(r.Context(), code, 0)
	})
}

func (s *Server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	if userFrom(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	data := s.newPageData(r)
	data.Data["form"] = &LoginForm{Errors: errorMap{}}
	s.render(w, r, http.StatusOK, "login_user.html", data)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	if userFrom(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	login := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")

	form := &LoginForm{Username: login, Errors: errorMap{}}

	user, err := s.db.UserByLogin(r.Context(), login)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Error("look up user", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}

	// The route's limit is per client IP, which does nothing against a spray
	// spread over many addresses, so each account gets its own budget too.
	// Unknown logins are counted the same way, keyed on the submitted string,
	// so the limit cannot be used to tell which accounts exist.
	//
	// A single budget would let anyone lock the owner out by guessing wrong, so
	// each client has its own, and only the larger one counts them all. A client
	// that has spent its own no longer adds to the larger one.
	account := "login:" + strings.ToLower(login)
	if user != nil {
		account = "user:" + strconv.FormatInt(user.ID, 10)
	}
	client := rateLimitClient(s.geo.ClientIP(r))
	if !s.allowAccount(w, r, "login_account_client", account+" "+client) ||
		!s.allowKeyed(w, r, "login_account", account, s.limits.LoginAccountTotal) {
		return
	}

	// Hash even when the account does not exist. scrypt costs ~100ms, so
	// returning early on an unknown user would time-distinguish it from a wrong
	// password and turn login into a username oracle.
	ok := user != nil && security.CheckPasswordHash(user.PasswordHash, password)
	if user == nil {
		security.CheckPasswordHash(dummyPasswordHash, password)
	}

	if !ok {
		// The submitted name is left out: people type passwords into that box.
		var failedID int64
		if user != nil {
			failedID = user.ID
		}
		s.audit(r, "login_failed", failedID)
		sess.AddFlash("danger", "Login Unsuccessful. Please check username/email and password")
		// Also attach it to the field, so the message appears next to the input
		// rather than only in a banner that may be scrolled off a short screen.
		form.Errors.add("password", "Incorrect username/email or password.")
		data := s.newPageData(r)
		data.Data["form"] = form
		s.render(w, r, http.StatusOK, "login_user.html", data)
		return
	}

	// Transparently upgrade hashes left behind by the old deployment.
	if security.NeedsRehash(user.PasswordHash) {
		if hash, err := security.GeneratePasswordHash(password); err == nil {
			if err := s.db.SetUserPasswordHash(r.Context(), user.ID, hash); err != nil {
				s.log.Warn("upgrade password hash", "user", user.ID, "error", err)
			}
		}
	}

	// isSafeRedirect admits only same-site relative paths, which gosec's taint
	// analysis cannot follow through the helper.
	next := r.URL.Query().Get("next")
	if !isSafeRedirect(next) {
		next = "/"
	}
	if user.TOTPEnabled {
		// The epoch is pinned now, so a log-out-everywhere between the password
		// and the second factor invalidates this half-finished login too.
		sess.BeginTwoFactor(user.ID, user.SessionEpoch, next)
		http.Redirect(w, r, "/login/totp", http.StatusSeeOther)
		return
	}

	if err := sess.Login(user.ID, user.SessionEpoch); err != nil {
		s.log.Error("start session", "user", user.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	s.audit(r, "login", user.ID)
	if next != "/" {
		http.Redirect(w, r, next, http.StatusSeeOther) // #nosec G710 -- validated by isSafeRedirect
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// isSafeRedirect permits only same-site relative targets, so `next` cannot be
// turned into an open redirect. It also requires the target to already be in
// the form http.Redirect will emit: that function runs path.Clean on relative
// targets, so validating only the raw string would let "/x/../\evil.com" pass
// and then become "/\evil.com", which browsers read as the authority
// "//evil.com". Accepting only canonical targets means what is checked is
// exactly what is sent.
func isSafeRedirect(target string) bool {
	canonical, ok := canonicalRedirect(target)
	return ok && canonical == target
}

// canonicalRedirect validates a relative target and returns it as
// http.Redirect would rewrite it.
func canonicalRedirect(target string) (string, bool) {
	if target == "" || target[0] != '/' ||
		(len(target) > 1 && (target[1] == '/' || target[1] == '\\')) ||
		strings.ContainsRune(target, '\\') {
		return "", false
	}
	for i := 0; i < len(target); i++ {
		if c := target[i]; c < 0x20 || c == 0x7f {
			return "", false
		}
	}

	// Mirror http.Redirect's normalisation of a relative target.
	p, query, hasQuery := strings.Cut(target, "?")
	trailing := strings.HasSuffix(p, "/")
	p = path.Clean(p)
	if trailing && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	canonical := p
	if hasQuery {
		canonical += "?" + query
	}

	if strings.HasPrefix(canonical, "//") {
		return "", false
	}
	u, err := url.Parse(canonical)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" ||
		!strings.HasPrefix(u.Path, "/") {
		return "", false
	}
	return canonical, true
}

func (s *Server) handleRegisterForm(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	if s.cfg.DisableRegistration {
		sess.AddFlash("info", "Registration is currently disabled.")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if userFrom(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	data := s.newPageData(r)
	data.Data["form"] = &RegisterForm{Errors: errorMap{}}
	s.render(w, r, http.StatusOK, "register.html", data)
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	if s.cfg.DisableRegistration {
		sess.AddFlash("info", "Registration is currently disabled.")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	form := &RegisterForm{
		Username: strings.TrimSpace(r.PostFormValue("username")),
		Email:    strings.TrimSpace(r.PostFormValue("email")),
		Errors:   errorMap{},
	}
	password := r.PostFormValue("password")

	renderForm := func() {
		data := s.newPageData(r)
		data.Data["form"] = form
		s.render(w, r, http.StatusOK, "register.html", data)
	}

	if !form.Validate(password) {
		renderForm()
		return
	}

	if taken, err := s.db.UsernameTaken(r.Context(), form.Username); err != nil {
		s.log.Error("check username", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	} else if taken {
		form.Errors.add("username", "That username is already taken.")
		renderForm()
		return
	}

	if taken, err := s.db.EmailTaken(r.Context(), form.Email); err != nil {
		s.log.Error("check email", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	} else if taken {
		form.Errors.add("email", "That email is already registered.")
		renderForm()
		return
	}

	hash, err := security.GeneratePasswordHash(password)
	if err != nil {
		s.log.Error("hash password", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}

	user := &store.User{
		Username:     form.Username,
		Email:        form.Email,
		PasswordHash: hash,
		// No API key yet: it could never be shown, since only its hash is
		// stored. The user generates one from the dashboard when needed.
	}
	if err := s.db.CreateUser(r.Context(), user); err != nil {
		s.log.Error("create user", "error", err)
		form.Errors.add("username", "Could not create the account. Please try again.")
		renderForm()
		return
	}

	sess.AddFlash("success", "Your account has been created! You can now log in.")
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r)
	// Clearing the cookie only affects this browser. Revoking the id also ends
	// any copy of the cookie someone else retained.
	if sess.UserID != 0 && sess.SID != "" {
		if err := s.db.RevokeSession(r.Context(), sess.SID, time.Now().Add(session.MaxAge)); err != nil {
			// Clearing only the local cookie would report a logout that left
			// any copy of it working, so say it failed instead.
			s.log.Error("revoke session on logout", "user", sess.UserID, "error", err)
			sess.AddFlash("danger", "Could not log out. Please try again.")
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	sess.Logout()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// handleLogoutAll revokes every session of the current user, on every device,
// by bumping the epoch their cookies must match. This one is logged out too.
func (s *Server) handleLogoutAll(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	sess := sessionFrom(r)
	if _, err := s.db.BumpSessionEpoch(r.Context(), user.ID); err != nil {
		s.log.Error("revoke sessions", "user", user.ID, "error", err)
		sess.AddFlash("danger", "Could not log out other sessions.")
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	}
	s.audit(r, "logout_all", user.ID)
	sess.Logout()
	sess.AddFlash("success", "You have been logged out on all devices.")
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// allowAccount applies the per-account login budget on top of the per-IP route
// limit, rendering the 429 page and returning false when it is spent.
func (s *Server) allowAccount(w http.ResponseWriter, r *http.Request, scope, account string) bool {
	return s.allowKeyed(w, r, scope, account, s.limits.LoginAccount)
}

// allowKeyed applies rules to a caller-chosen identity. The identity is hashed
// first: the login form's is the submitted username, which may be as large as
// the request body, and every distinct value is a counter kept for the whole
// window, so raw keys let one client grow the limiter's memory (or Redis)
// by megabytes per request.
func (s *Server) allowKeyed(w http.ResponseWriter, r *http.Request, scope, identity string, rules ratelimit.Rules) bool {
	sum := sha256.Sum256([]byte(identity))
	res := s.limiter.Allow(r.Context(), scope, hex.EncodeToString(sum[:16]), rules)
	if res.Allowed {
		return true
	}
	s.metrics.rateLimited.WithLabelValues(scope).Inc()
	s.renderRateLimited(w, r, res.RetryAfter)
	return false
}

// pagination describes the dashboard's page controls.
type pagination struct {
	Page    int
	Pages   int
	Total   int64
	HasPrev bool
	HasNext bool
	PrevNum int
	NextNum int
}

// Numbers returns the page numbers to render, with 0 marking an ellipsis.
func (p pagination) Numbers() []int {
	if p.Pages <= 0 {
		return nil
	}
	if p.Pages <= 9 {
		return seq(1, p.Pages)
	}

	var out []int
	add := func(n int) {
		if len(out) > 0 && out[len(out)-1] == n {
			return
		}
		out = append(out, n)
	}

	add(1)
	if p.Page-2 > 2 {
		add(0)
	}
	for n := max(2, p.Page-2); n <= min(p.Pages-1, p.Page+2); n++ {
		add(n)
	}
	if p.Page+2 < p.Pages-1 {
		add(0)
	}
	add(p.Pages)
	return out
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	s.renderDashboard(w, r, "")
}

// renderDashboard renders the dashboard. newAPIKey is shown exactly once, right
// after it was generated: only its hash is stored, so it cannot be shown again.
func (s *Server) renderDashboard(w http.ResponseWriter, r *http.Request, newAPIKey string) {
	user := userFrom(r)

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	stats, err := s.db.DashboardStats(r.Context(), user.ID)
	if err != nil {
		s.log.Error("dashboard stats", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}

	pages := int((stats.TotalLinks + dashboardPageSize - 1) / dashboardPageSize)
	if pages < 1 {
		pages = 1
	}
	if page > pages {
		page = pages
	}

	urls, err := s.db.UserURLs(r.Context(), user.ID, dashboardPageSize, (page-1)*dashboardPageSize)
	if err != nil {
		s.log.Error("list user links", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}

	data := s.newPageData(r)
	data.Data["new_api_key"] = newAPIKey
	data.Data["stats"] = stats
	data.Data["urls"] = urls
	data.Data["pagination"] = pagination{
		Page: page, Pages: pages, Total: stats.TotalLinks,
		HasPrev: page > 1, HasNext: page < pages,
		PrevNum: page - 1, NextNum: page + 1,
	}
	s.render(w, r, http.StatusOK, "dashboard.html", data)
}

// handleRegenerateAPIKey replaces the account's API key after reauthentication
// and shows the new plaintext key exactly once.
func (s *Server) handleRegenerateAPIKey(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	sess := sessionFrom(r)

	// The API key is a long-lived bearer credential that outlives logout and
	// session revocation, so minting one needs the password (and second factor)
	// rather than just a session cookie.
	switch s.reauthenticate(w, r, user.ID) {
	case reauthOK:
	case reauthFailed:
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	default:
		return
	}

	key := uuid.NewString()
	if err := s.db.SetAPIKey(r.Context(), user.ID, key); err != nil {
		s.log.Error("regenerate api key", "error", err)
		sess.AddFlash("danger", "Could not regenerate the API key.")
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	// Rendered directly rather than redirected: the key must not travel through
	// the session cookie or a URL, and this response is the only time it exists
	// in clear.
	s.audit(r, "api_key_regenerated", user.ID)
	w.Header().Set("Cache-Control", "no-store")
	sess.AddFlash("success", "API Key regenerated successfully. Copy it now; it will not be shown again.")
	s.renderDashboard(w, r, key)
}

// ownedLink loads a link and confirms the current user owns it.
func (s *Server) ownedLink(w http.ResponseWriter, r *http.Request) *store.URL {
	code := shortcode.Normalize(r.PathValue("code"))
	link, err := s.db.URLByShortCode(r.Context(), code)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound)
		return nil
	}
	if err != nil {
		s.log.Error("load link", "code", code, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return nil
	}

	user := userFrom(r)
	if user == nil || link.UserID == nil || *link.UserID != user.ID {
		s.renderError(w, r, http.StatusForbidden)
		return nil
	}
	return link
}

func (s *Server) handleToggleStatus(w http.ResponseWriter, r *http.Request) {
	link := s.ownedLink(w, r)
	if link == nil {
		return
	}
	if link.IsDraft {
		apiError(w, http.StatusConflict, "Publish the draft before changing its status.")
		return
	}
	enabled, err := s.db.SetURLEnabledToggle(r.Context(), link.ID)
	if err != nil {
		s.log.Error("toggle link status", "error", err)
		apiError(w, http.StatusInternalServerError, "Could not update the link.")
		return
	}
	// Report the schedule-aware state too. The badge means "resolving right
	// now", which enabling cannot achieve for an expired or not-yet-started
	// link — showing "Active" on one produces a link that 410s when clicked.
	link.IsEnabled = enabled
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     link.Status(),
		"is_enabled": enabled,
		"is_active":  link.IsActive(),
	})
}

func (s *Server) handlePublish(w http.ResponseWriter, r *http.Request) {
	link := s.ownedLink(w, r)
	if link == nil {
		return
	}
	if err := s.db.PublishURL(r.Context(), link.ID); err != nil {
		s.log.Error("publish draft", "error", err)
		if wantsJSON(r) {
			apiError(w, http.StatusInternalServerError, "Could not publish the draft.")
			return
		}
		sessionFrom(r).AddFlash("danger", "Could not publish the draft.")
	} else {
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, map[string]any{"status": "published"})
			return
		}
		sessionFrom(r).AddFlash("success", "Draft published successfully.")
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleExportLinks(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="my_links.csv"`)

	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"Short Code", "Long URL", "Clicks", "Created At", "Last Accessed", "Expires At"})
	started := false
	err := s.db.EachUserURL(r.Context(), user.ID, func(l *store.URL) error {
		started = true
		return cw.Write([]string{
			sanitizeCSVField(l.ShortCode),
			sanitizeCSVField(l.LongURL),
			sanitizeCSVField(l.ClicksCount),
			sanitizeCSVField(l.CreatedAt.Format("2006-01-02T15:04:05")),
			sanitizeCSVField(optionalTime(l.LastAccessedAt)),
			sanitizeCSVField(optionalTime(l.ExpiresAt)),
		})
	})
	if err != nil {
		s.log.Error("export links", "error", err)
		if started {
			// Part of the list may be on its way already. Break the download off,
			// so that it fails visibly instead of looking complete.
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("Content-Disposition")
		w.Header().Del("Content-Type")
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	cw.Flush()
}

func (s *Server) handleBulkDelete(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	sess := sessionFrom(r)

	if err := r.ParseForm(); err != nil {
		sess.AddFlash("warning", "Could not read the submitted form.")
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}

	raw := r.PostForm["link_ids"]
	if len(raw) == 0 {
		sess.AddFlash("warning", "No links selected.")
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}

	ids := make([]int64, 0, len(raw))
	for _, v := range raw {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}

	deleted, err := s.db.DeleteUserURLs(r.Context(), user.ID, ids)
	if err != nil {
		s.log.Error("bulk delete", "error", err)
		sess.AddFlash("danger", "Could not delete the selected links.")
	} else {
		sess.AddFlash("info", "Successfully deleted "+strconv.FormatInt(deleted, 10)+" links.")
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleEditForm(w http.ResponseWriter, r *http.Request) {
	link := s.ownedLink(w, r)
	if link == nil {
		return
	}

	form := &EditForm{
		LongURL:          link.LongURL,
		IOSTargetURL:     link.IOSTargetURL,
		AndroidTargetURL: link.AndroidTargetURL,
		PreviewMode:      link.PreviewMode,
		StatsEnabled:     link.StatsEnabled,
		IsDraft:          link.IsDraft,
		Errors:           errorMap{},
	}
	if link.StartAt != nil {
		form.StartDate = link.StartAt.UTC().Format("2006-01-02")
		form.StartTime = link.StartAt.UTC().Format("15:04")
	}
	if link.EndAt != nil {
		form.EndDate = link.EndAt.UTC().Format("2006-01-02")
		form.EndTime = link.EndAt.UTC().Format("15:04")
	}
	if link.ExpiresAt != nil {
		// Round up, and leave the field blank once under an hour remains. int()
		// floors, so a link with 45 minutes left pre-filled "0" — and 0 means
		// "never" — so saving an edit to any other field silently made the link
		// permanent. Blank means "not given", which preserves the stored expiry.
		hours := int(math.Ceil(time.Until(*link.ExpiresAt).Hours()))
		if hours >= 1 {
			form.ExpiryHours = strconv.Itoa(hours)
		}
		// Show the absolute time too, so "leave blank to keep it" is legible.
		data := s.newPageData(r)
		data.Data["form"] = form
		data.Data["short_code"] = link.ShortCode
		data.Data["expires_at"] = link.ExpiresAt.Format("2006-01-02 15:04 UTC")
		s.render(w, r, http.StatusOK, "edit_url.html", data)
		return
	}

	data := s.newPageData(r)
	data.Data["form"] = form
	data.Data["short_code"] = link.ShortCode
	s.render(w, r, http.StatusOK, "edit_url.html", data)
}

func (s *Server) handleEdit(w http.ResponseWriter, r *http.Request) {
	link := s.ownedLink(w, r)
	if link == nil {
		return
	}
	wasDraft := link.IsDraft
	sess := sessionFrom(r)

	form := bindEditForm(r)
	in, ok := form.Validate()

	renderForm := func() {
		data := s.newPageData(r)
		data.Data["form"] = form
		data.Data["short_code"] = link.ShortCode
		s.render(w, r, http.StatusOK, "edit_url.html", data)
	}

	if !ok {
		renderForm()
		return
	}

	// A destination left as it was only has to pass the blocklist, so a link
	// stored before the stricter creation rules can still have its other
	// settings edited.
	allowed := func(target, stored string) bool {
		return s.acceptableURL(target) || (target == stored && s.safety.IsSafeURL(target))
	}
	if !allowed(in.LongURL, link.LongURL) {
		form.Errors.add("long_url", "That destination URL is blocked or invalid.")
		renderForm()
		return
	}
	if in.IOSTargetURL != "" && !allowed(in.IOSTargetURL, link.IOSTargetURL) {
		form.Errors.add("ios_target_url", "iOS target URL is blocked or invalid.")
		renderForm()
		return
	}
	if in.AndroidTargetURL != "" && !allowed(in.AndroidTargetURL, link.AndroidTargetURL) {
		form.Errors.add("android_target_url", "Android target URL is blocked or invalid.")
		renderForm()
		return
	}

	link.LongURL = in.LongURL
	link.IOSTargetURL = in.IOSTargetURL
	link.AndroidTargetURL = in.AndroidTargetURL
	link.PreviewMode = in.PreviewMode
	link.StatsEnabled = in.StatsEnabled
	link.StartAt = in.StartAt
	link.EndAt = in.EndAt
	link.IsDraft = in.IsDraft
	if in.ExpiryGiven {
		if in.ExpiryNever {
			link.ExpiresAt = nil
		} else {
			link.ExpiresAt = in.ExpiresAt
		}
	}

	if err := s.db.UpdateURL(r.Context(), link); err != nil {
		s.log.Error("update link", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	if wasDraft && !link.IsDraft {
		if err := s.db.PublishURL(r.Context(), link.ID); err != nil {
			s.log.Error("publish edited draft", "error", err)
			s.renderError(w, r, http.StatusInternalServerError)
			return
		}
	}

	sess.AddFlash("success", "Link updated successfully.")
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	link := s.ownedLink(w, r)
	if link == nil {
		return
	}
	sess := sessionFrom(r)

	if err := s.db.DeleteURL(r.Context(), link.ID); err != nil {
		s.log.Error("delete link", "error", err)
		sess.AddFlash("danger", "Could not delete the link.")
	} else {
		sess.AddFlash("info", "Link deleted successfully.")
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleAPIDocs(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "api_docs.html", s.newPageData(r))
}

func (s *Server) handleDataUsage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "data_usage.html", s.newPageData(r))
}

func (s *Server) handleTerms(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "terms.html", s.newPageData(r))
}

func (s *Server) handleRobots(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.EnableSEO {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	s.render(w, r, http.StatusOK, "robots.txt", s.newPageData(r))
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.EnableSEO {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	s.render(w, r, http.StatusOK, "sitemap.xml", s.newPageData(r))
}
