package web

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/arumes31/redrx/internal/config"
	"github.com/arumes31/redrx/internal/ratelimit"
	"github.com/arumes31/redrx/internal/security"
	"github.com/arumes31/redrx/internal/shortcode"
	"github.com/arumes31/redrx/internal/store"
)

func TestAcceptableURLRejectsCredentialsAndOversize(t *testing.T) {
	srv, _ := newTestServer(t)
	cases := map[string]bool{
		"https://example.com/path":                           true,
		"https://bank.example@evil.example/":                 false,
		"https://user:pw@example.com/":                       false,
		"https://example.com/" + strings.Repeat("a", 4096):   false,
		"https://example.com/?q=" + strings.Repeat("a", 512): true,
	}
	for target, want := range cases {
		if got := srv.acceptableURL(target); got != want {
			t.Errorf("acceptableURL(%.40q) = %v, want %v", target, got, want)
		}
	}
}

func TestReservedCustomCodesAreRejected(t *testing.T) {
	for _, code := range []string{"login", "Dashboard", "API", "link-auth"} {
		if _, err := shortcode.ValidateCustom(code); err == nil {
			t.Errorf("ValidateCustom(%q) accepted a route name", code)
		}
	}
	if _, err := shortcode.ValidateCustom("my-login"); err != nil {
		t.Errorf("ValidateCustom rejected an ordinary code: %v", err)
	}
}

func TestRegistrationPolicy(t *testing.T) {
	cases := []struct {
		username, email, password, badField string
	}{
		{"carol", "carol@example.com", "long-enough", ""},
		{"Zoë_99", "zoe@example.com", "long-enough", ""},
		{"carol", "carol@example.com", "short7!", "password"},
		{"car ol", "carol@example.com", "long-enough", "username"},
		{"car\u200bol", "carol@example.com", "long-enough", "username"},
		{"carol", strings.Repeat("a", 120) + "@example.com", "long-enough", "email"},
	}
	for _, c := range cases {
		form := &RegisterForm{Username: c.username, Email: c.email}
		ok := form.Validate(c.password)
		if ok != (c.badField == "") || (c.badField != "" && form.Errors.Get(c.badField) == "") {
			t.Errorf("Validate(%q, %.20q, %q): ok=%v errors=%v, want error on %q",
				c.username, c.email, c.password, ok, form.Errors, c.badField)
		}
	}
}

func TestSecurityHeadersAreTight(t *testing.T) {
	srv, _ := newTestServer(t)
	h := get(t, srv, "/").Header()
	csp := h.Get("Content-Security-Policy")
	if strings.Contains(csp, "http") || !strings.Contains(csp, "form-action 'self'") {
		t.Errorf("CSP = %q, want no third-party origins and a form-action", csp)
	}
	for name, want := range map[string]string{
		"X-Frame-Options":        "SAMEORIGIN",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := h.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"Permissions-Policy", "Cross-Origin-Opener-Policy"} {
		if h.Get(name) == "" {
			t.Errorf("%s header is missing", name)
		}
	}
	cookie := login(t, srv, "alice", "alice-password")
	if cc := getWithCookie(t, srv, "/dashboard", cookie).Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("dashboard Cache-Control = %q, want no-store", cc)
	}
}

func TestClickStoresReferrerHostOnly(t *testing.T) {
	srv, db := newTestServer(t)
	ctx := context.Background()
	link := &store.URL{ShortCode: "REFER1", LongURL: "https://dest.example.com/",
		PreviewMode: true, StatsEnabled: true, IsEnabled: true}
	if err := db.CreateURL(ctx, link); err != nil {
		t.Fatalf("CreateURL: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/REFER1", nil)
	req.Host = "short.example.com"
	req.Header.Set("Referer", "https://mail.example.org/inbox/123?token=secret")
	srv.ServeHTTP(httptest.NewRecorder(), req)

	clicks, err := db.RecentClicks(ctx, link.ID, 1)
	if err != nil || len(clicks) != 1 {
		t.Fatalf("RecentClicks = %v, %v; want one click", clicks, err)
	}
	if clicks[0].Referrer != "mail.example.org" {
		t.Errorf("stored referrer = %q, want only the host", clicks[0].Referrer)
	}
}

func TestLinkUnlockIsLimitedPerLink(t *testing.T) {
	srv, db := newTestServer(t, func(c *config.Config) {
		c.RateLimitAuth = "1000 per hour"
		c.RateLimitLinkUnlock = "2 per hour"
	})
	hash, err := security.GeneratePasswordHash("link-password")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if err := db.CreateURL(context.Background(), &store.URL{ShortCode: "GUARD2",
		LongURL: "https://protected.example.com/", PasswordHash: hash, IsEnabled: true}); err != nil {
		t.Fatalf("CreateURL: %v", err)
	}

	page := get(t, srv, "/link-auth/GUARD2")
	cookie := sessionCookie(t, page.Result())
	form := url.Values{"password": {"wrong"}, "csrf_token": {extractCSRF(t, page.Body.String())}}
	// Different addresses, so only the per-link budget can stop the third.
	var codes []int
	for _, ip := range []string{"192.0.2.1:1000", "192.0.2.2:1000", "192.0.2.3:1000"} {
		codes = append(codes, postForm(t, srv, "/link-auth/GUARD2", cookie, form, ip).Code)
	}
	if codes[0] != http.StatusOK || codes[1] != http.StatusOK || codes[2] != http.StatusTooManyRequests {
		t.Errorf("link password attempts from three IPs = %v, want [200 200 429]", codes)
	}

	// The budget belongs to one link, not to all of them.
	if err := db.CreateURL(context.Background(), &store.URL{ShortCode: "GUARD3",
		LongURL: "https://protected.example.com/", PasswordHash: hash, IsEnabled: true}); err != nil {
		t.Fatalf("CreateURL: %v", err)
	}
	if code := postForm(t, srv, "/link-auth/GUARD3", cookie, form, "192.0.2.4:1000").Code; code != http.StatusOK {
		t.Errorf("a different link was throttled (%d)", code)
	}
}

// keyRecorder notes the longest key the limiter stores.
type keyRecorder struct {
	ratelimit.Backend
	longest int
}

func (k *keyRecorder) Incr(ctx context.Context, key string, window time.Duration) (int64, error) {
	k.longest = max(k.longest, len(key))
	return k.Backend.Incr(ctx, key, window)
}

// A megabyte-long username must not become a megabyte-long limiter key.
func TestLoginLimiterKeyIsBounded(t *testing.T) {
	srv, _ := newTestServer(t, func(c *config.Config) { c.RateLimitLoginAccount = "5 per hour" })
	backend := &keyRecorder{Backend: srv.limiter.Backend()}
	srv.limiter = ratelimit.New(backend)
	t.Cleanup(func() { _ = srv.limiter.Close() })

	page := get(t, srv, "/login")
	form := url.Values{"username": {strings.Repeat("x", 100_000)}, "password": {"wrong"},
		"csrf_token": {extractCSRF(t, page.Body.String())}}
	postForm(t, srv, "/login", sessionCookie(t, page.Result()), form, "")
	if backend.longest == 0 || backend.longest > 128 {
		t.Errorf("longest limiter key = %d bytes, want a short bounded key", backend.longest)
	}
}

func TestChangePasswordSignsOutOtherSessions(t *testing.T) {
	srv, _ := newTestServer(t)
	here := login(t, srv, "alice", "alice-password")
	elsewhere := login(t, srv, "alice", "alice-password")

	page := getWithCookie(t, srv, "/settings/security", here)
	here = sessionCookieOr(page.Result(), here)
	change := func(current, next string) *httptest.ResponseRecorder {
		return postForm(t, srv, "/settings/password", here, url.Values{
			"csrf_token": {extractCSRF(t, page.Body.String())},
			"password":   {current}, "new_password": {next}}, "")
	}

	if rec := change("wrong-password", "a-new-password"); rec.Code != http.StatusSeeOther {
		t.Fatalf("change with a wrong password = %d, want 303", rec.Code)
	}
	if code := getWithCookie(t, srv, "/dashboard", elsewhere).Code; code != http.StatusOK {
		t.Fatalf("a rejected change signed the other session out (%d)", code)
	}
	if rec := change("alice-password", "short"); rec.Code != http.StatusSeeOther {
		t.Fatalf("change to a short password = %d, want 303", rec.Code)
	}
	if code := getWithCookie(t, srv, "/dashboard", elsewhere).Code; code != http.StatusOK {
		t.Fatalf("a too-short new password was accepted (%d)", code)
	}

	rec := change("alice-password", "a-new-password")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("change password = %d, want 303", rec.Code)
	}
	here = sessionCookieOr(rec.Result(), here)
	if code := getWithCookie(t, srv, "/dashboard", here).Code; code != http.StatusOK {
		t.Errorf("the session that changed the password was signed out (%d)", code)
	}
	if code := getWithCookie(t, srv, "/dashboard", elsewhere).Code; code != http.StatusSeeOther {
		t.Errorf("another session survived the password change (%d)", code)
	}
	login(t, srv, "alice", "a-new-password")
}

func TestDeleteAccountErasesItsData(t *testing.T) {
	srv, db := newTestServer(t)
	ctx := context.Background()
	user, err := db.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatalf("load fixture user: %v", err)
	}
	link := &store.URL{UserID: &user.ID, ShortCode: "MINE01", LongURL: "https://mine.example.com/", IsEnabled: true}
	if err := db.CreateURL(ctx, link); err != nil {
		t.Fatalf("CreateURL: %v", err)
	}
	if err := db.RecordClick(ctx, &store.Click{URLID: link.ID}); err != nil {
		t.Fatalf("RecordClick: %v", err)
	}

	// Someone else's data, which must survive.
	other := &store.User{Username: "dave", Email: "dave@example.com", PasswordHash: user.PasswordHash}
	if err := db.CreateUser(ctx, other); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if other.SessionEpoch == 0 {
		t.Error("a new account starts at session epoch 0, so a deleted account's cookie could fit it")
	}
	theirs := &store.URL{UserID: &other.ID, ShortCode: "THEIRS", LongURL: "https://theirs.example.com/", IsEnabled: true}
	if err := db.CreateURL(ctx, theirs); err != nil {
		t.Fatalf("CreateURL: %v", err)
	}
	if err := db.RecordClick(ctx, &store.Click{URLID: theirs.ID}); err != nil {
		t.Fatalf("RecordClick: %v", err)
	}

	cookie := login(t, srv, "alice", "alice-password")
	page := getWithCookie(t, srv, "/settings/security", cookie)
	cookie = sessionCookieOr(page.Result(), cookie)
	token := extractCSRF(t, page.Body.String())

	postForm(t, srv, "/settings/delete-account", cookie, url.Values{"csrf_token": {token}, "password": {"wrong"}}, "")
	if _, err := db.UserByID(ctx, user.ID); err != nil {
		t.Fatalf("a wrong password deleted the account: %v", err)
	}

	rec := postForm(t, srv, "/settings/delete-account", cookie,
		url.Values{"csrf_token": {token}, "password": {"alice-password"}}, "")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete account = %d, want 303", rec.Code)
	}
	if _, err := db.UserByID(ctx, user.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("user after deletion: %v, want ErrNotFound", err)
	}
	if _, err := db.URLByShortCode(ctx, "MINE01"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("link after account deletion: %v, want ErrNotFound", err)
	}
	var left int
	if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM clicks WHERE url_id = ?", link.ID).Scan(&left); err != nil || left != 0 {
		t.Errorf("clicks left after account deletion = %d (%v), want 0", left, err)
	}
	if code := getWithCookie(t, srv, "/dashboard", cookie).Code; code != http.StatusSeeOther {
		t.Errorf("deleted account's cookie still reaches the dashboard (%d)", code)
	}
	if kept, err := db.RecentClicks(ctx, theirs.ID, 5); err != nil || len(kept) != 1 {
		t.Errorf("another account's clicks after the deletion = %d (%v), want 1", len(kept), err)
	}

	// Retention removes only what is older than the cutoff.
	if n, err := db.PurgeClicksBefore(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Errorf("purge of a fresh click removed %d (%v), want 0", n, err)
	}
	if n, err := db.PurgeClicksBefore(ctx, time.Now().Add(time.Hour)); err != nil || n == 0 {
		t.Errorf("purge past the click removed %d (%v), want at least 1", n, err)
	}
}

// TestRateLimitClientIdentity checks that a client cannot get a fresh budget by
// changing the parts of its address that it controls.
func TestRateLimitClientIdentity(t *testing.T) {
	for name, vary := range map[string]func(r *http.Request, i int){
		"addresses in one IPv6 /64": func(r *http.Request, i int) {
			r.RemoteAddr = fmt.Sprintf("[2001:db8::%d]:1234", i+1)
		},
		"own X-Forwarded-For line above the proxy's": func(r *http.Request, i int) {
			r.Header.Add("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
			r.Header.Add("X-Forwarded-For", "203.0.113.5")
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newTestServer(t, func(c *config.Config) {
				c.RateLimitLogin = "2 per hour"
				_, proxy, _ := net.ParseCIDR("192.0.2.0/24") // httptest's peer address
				c.TrustedProxies = []*net.IPNet{proxy}
			})
			var last int
			for i := range 3 {
				req := httptest.NewRequest(http.MethodPost, "/login", nil)
				vary(req, i)
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, req)
				last = rec.Code
			}
			if last != http.StatusTooManyRequests {
				t.Errorf("third request = %d, want 429", last)
			}
		})
	}
	if a, b := rateLimitClient("2001:db8:0:1::1"), rateLimitClient("2001:db8:0:2::1"); a == b {
		t.Errorf("two /64 networks share the identity %q", a)
	}
	if got := rateLimitClient("203.0.113.5"); got != "203.0.113.5" {
		t.Errorf("IPv4 identity = %q, want the address itself", got)
	}
}
