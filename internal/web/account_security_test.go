package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/arumes31/redrx/internal/config"
	"github.com/arumes31/redrx/internal/store"
)

const legacyAPIKey = "11111111-2222-3333-4444-555555555555"

// getWithCookie fetches a page as the holder of a session cookie.
func getWithCookie(t *testing.T, srv *Server, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "short.example.com"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

// postForm submits a form as the holder of a session cookie.
func postForm(t *testing.T, srv *Server, path string, cookie *http.Cookie, form url.Values, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Host = "short.example.com"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func apiGet(t *testing.T, srv *Server, path, key string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "short.example.com"
	req.Header.Set("X-API-KEY", key)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec.Code
}

// sessionCookieOr returns the session cookie set on resp, or fallback when the
// response did not rewrite it.
func sessionCookieOr(resp *http.Response, fallback *http.Cookie) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == "redrx_session" {
			return c
		}
	}
	return fallback
}

func TestLogoutEverywhereRevokesOtherSessions(t *testing.T) {
	srv, _ := newTestServer(t)
	laptop := login(t, srv, "alice", "alice-password")
	phone := login(t, srv, "alice", "alice-password")

	page := getWithCookie(t, srv, "/settings/security", laptop)
	if page.Code != http.StatusOK {
		t.Fatalf("security settings = %d, want 200", page.Code)
	}
	token := extractCSRF(t, page.Body.String())
	laptop = sessionCookieOr(page.Result(), laptop)

	rec := postForm(t, srv, "/settings/logout-all", laptop, url.Values{"csrf_token": {token}}, "")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("logout-all = %d, want 303", rec.Code)
	}

	for name, cookie := range map[string]*http.Cookie{"phone": phone, "laptop": laptop} {
		if code := getWithCookie(t, srv, "/dashboard", cookie).Code; code != http.StatusSeeOther {
			t.Errorf("%s session still reaches the dashboard (%d) after logging out everywhere", name, code)
		}
	}

	// A fresh login still works.
	fresh := login(t, srv, "alice", "alice-password")
	if code := getWithCookie(t, srv, "/dashboard", fresh).Code; code != http.StatusOK {
		t.Errorf("a new login after logout-all reaches the dashboard with %d, want 200", code)
	}
}

func TestTOTPCodeCannotBeReplayed(t *testing.T) {
	srv, db := newTestServer(t)
	const secret = "JBSWY3DPEHPK3PXP"
	enableTestTOTP(t, srv, db, secret)
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}

	attempt := func() *httptest.ResponseRecorder {
		page := get(t, srv, "/login")
		cookie := sessionCookie(t, page.Result())
		form := url.Values{"username": {"alice"}, "password": {"alice-password"},
			"csrf_token": {extractCSRF(t, page.Body.String())}}
		rec := postForm(t, srv, "/login", cookie, form, "")
		if loc := rec.Header().Get("Location"); loc != "/login/totp" {
			t.Fatalf("password step redirected to %q, want /login/totp", loc)
		}
		pending := sessionCookie(t, rec.Result())
		page = getWithCookie(t, srv, "/login/totp", pending)
		form = url.Values{"code": {code}, "csrf_token": {extractCSRF(t, page.Body.String())}}
		return postForm(t, srv, "/login/totp", sessionCookieOr(page.Result(), pending), form, "")
	}

	if rec := attempt(); rec.Code != http.StatusSeeOther {
		t.Fatalf("first use of a valid TOTP code = %d, want 303", rec.Code)
	}
	if rec := attempt(); rec.Code == http.StatusSeeOther {
		t.Error("the same TOTP code completed a second login")
	}
}

// TestLoginIsLimitedPerAccount checks that a client guessing passwords is
// stopped without locking the owner out, and that guesses spread over many
// clients are stopped as well.
func TestLoginIsLimitedPerAccount(t *testing.T) {
	srv, _ := newTestServer(t, func(c *config.Config) {
		c.RateLimitLogin = "1000 per hour"
		c.RateLimitLoginAccount = "1 per hour"
	})

	page := get(t, srv, "/login")
	cookie := sessionCookie(t, page.Result())
	token := extractCSRF(t, page.Body.String())

	attempt := func(user, password string, host int) int {
		form := url.Values{"username": {user}, "password": {password}, "csrf_token": {token}}
		return postForm(t, srv, "/login", cookie, form, fmt.Sprintf("192.0.2.%d:1000", host)).Code
	}

	if code := attempt("alice", "wrong", 1); code != http.StatusOK {
		t.Fatalf("first wrong password = %d, want 200", code)
	}
	for range 20 {
		if code := attempt("alice", "wrong", 1); code != http.StatusTooManyRequests {
			t.Fatalf("wrong password past the client's budget = %d, want 429", code)
		}
	}
	if code := attempt("alice", "alice-password", 2); code != http.StatusSeeOther {
		t.Fatalf("the owner's login after someone else's wrong passwords = %d, want 303", code)
	}

	// Two of the account's ten attempts are used. New clients get the other eight.
	for host := 3; host <= 10; host++ {
		if code := attempt("alice", "wrong", host); code != http.StatusOK {
			t.Fatalf("wrong password from client %d = %d, want 200", host, code)
		}
	}
	if code := attempt("alice", "wrong", 11); code != http.StatusTooManyRequests {
		t.Errorf("wrong password past the account's budget = %d, want 429", code)
	}

	// Another account is unaffected.
	if code := attempt("bob@example.com", "wrong", 12); code != http.StatusOK {
		t.Errorf("a different account was throttled (%d)", code)
	}
}

func TestAPIKeysAreStoredHashedAndShownOnce(t *testing.T) {
	srv, db := newTestServer(t)
	ctx := context.Background()

	user, err := db.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatalf("load fixture user: %v", err)
	}
	if user.APIKey != store.HashAPIKey(legacyAPIKey) {
		t.Fatalf("legacy API key was not hashed by the migration: stored %q", user.APIKey)
	}

	cookie := login(t, srv, "alice", "alice-password")
	page := getWithCookie(t, srv, "/dashboard", cookie)
	cookie = sessionCookieOr(page.Result(), cookie)
	rec := postForm(t, srv, "/regenerate-api-key", cookie,
		url.Values{"csrf_token": {extractCSRF(t, page.Body.String())}, "password": {"alice-password"}}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("regenerate = %d, want 200 with the new key", rec.Code)
	}
	body := rec.Body.String()
	const marker = `id="apiKeyValue"`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatal("the regenerated key was not displayed")
	}
	_, rest, _ := strings.Cut(body[i:], `value="`)
	newKey, _, _ := strings.Cut(rest, `"`)
	if len(newKey) != len(legacyAPIKey) {
		t.Fatalf("displayed key %q does not look like a key", newKey)
	}

	if code := apiGet(t, srv, "/api/v1/ABC123", newKey); code != http.StatusOK {
		t.Errorf("the new key was rejected (%d)", code)
	}
	if code := apiGet(t, srv, "/api/v1/ABC123", legacyAPIKey); code != http.StatusUnauthorized {
		t.Errorf("the replaced key still works (%d)", code)
	}
	if code := apiGet(t, srv, "/api/v1/ABC123", store.HashAPIKey(newKey)); code != http.StatusUnauthorized {
		t.Errorf("the stored hash works as a key (%d)", code)
	}
	later := getWithCookie(t, srv, "/dashboard", sessionCookieOr(rec.Result(), cookie))
	if strings.Contains(later.Body.String(), newKey) {
		t.Error("the key was displayed again on a later dashboard view")
	}
}

func TestMetricsTokenIsEnforcedWhenSet(t *testing.T) {
	srv, _ := newTestServer(t, func(c *config.Config) { c.MetricsToken = "scrape-token" })

	for header, want := range map[string]int{
		"":                    http.StatusUnauthorized,
		"Bearer wrong":        http.StatusUnauthorized,
		"Bearer scrape-token": http.StatusOK,
	} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("GET /metrics with Authorization %q = %d, want %d", header, rec.Code, want)
		}
	}
}

// enrollTOTP turns on 2FA through the settings pages and returns the new
// secret and the session cookie that is current afterwards.
func enrollTOTP(t *testing.T, srv *Server, cookie *http.Cookie) (string, *http.Cookie) {
	t.Helper()
	page := getWithCookie(t, srv, "/settings/security", cookie)
	cookie = sessionCookieOr(page.Result(), cookie)
	rec := postForm(t, srv, "/settings/totp/start", cookie,
		url.Values{"csrf_token": {extractCSRF(t, page.Body.String())}, "password": {"alice-password"}}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("start TOTP = %d, want 200", rec.Code)
	}
	cookie = sessionCookieOr(rec.Result(), cookie)
	body := rec.Body.String()
	const marker = `user-select-all">`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatal("no manual setup code on the enrollment page")
	}
	secret, _, _ := strings.Cut(body[i+len(marker):], "<")
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}

	rec = postForm(t, srv, "/settings/totp/confirm", cookie,
		url.Values{"code": {code}, "csrf_token": {extractCSRF(t, body)}}, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "recoveryCodes") {
		t.Fatalf("confirm TOTP = %d, want 200 with recovery codes", rec.Code)
	}
	return secret, sessionCookieOr(rec.Result(), cookie)
}

// TestEnablingTOTPKeepsCurrentSessionOnly checks that the session epoch bump
// on a 2FA change revokes other sessions but not the one that made the change.
func TestEnablingTOTPKeepsCurrentSessionOnly(t *testing.T) {
	srv, _ := newTestServer(t)
	current := login(t, srv, "alice", "alice-password")
	other := login(t, srv, "alice", "alice-password")
	_, current = enrollTOTP(t, srv, current)

	if code := getWithCookie(t, srv, "/dashboard", current).Code; code != http.StatusOK {
		t.Errorf("the session that enabled 2FA was logged out (%d)", code)
	}
	if code := getWithCookie(t, srv, "/dashboard", other).Code; code != http.StatusSeeOther {
		t.Errorf("another session survived enabling 2FA (%d)", code)
	}
}

// TestRegeneratingAPIKeyRequiresPassword checks that a session cookie alone
// cannot mint a new API key, which would outlive every session revocation.
func TestRegeneratingAPIKeyRequiresPassword(t *testing.T) {
	srv, db := newTestServer(t)
	ctx := context.Background()
	before, err := db.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatalf("load fixture user: %v", err)
	}

	cookie := login(t, srv, "alice", "alice-password")
	for _, password := range []string{"", "wrong-password"} {
		page := getWithCookie(t, srv, "/dashboard", cookie)
		cookie = sessionCookieOr(page.Result(), cookie)
		rec := postForm(t, srv, "/regenerate-api-key", cookie,
			url.Values{"csrf_token": {extractCSRF(t, page.Body.String())}, "password": {password}}, "")
		if rec.Code != http.StatusSeeOther {
			t.Errorf("regenerate with password %q = %d, want 303", password, rec.Code)
		}
		if strings.Contains(rec.Body.String(), `id="apiKeyValue"`) {
			t.Errorf("a key was disclosed with password %q", password)
		}
		cookie = sessionCookieOr(rec.Result(), cookie)
	}
	after, err := db.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if after.APIKey != before.APIKey {
		t.Error("the API key was replaced without the password")
	}
	if code := apiGet(t, srv, "/api/v1/ABC123", legacyAPIKey); code != http.StatusOK {
		t.Errorf("the existing key stopped working (%d)", code)
	}
}

// TestTOTPEnrollmentRequiresPassword checks that a session cookie alone cannot
// bind an authenticator, which would lock the owner out of the account.
func TestTOTPEnrollmentRequiresPassword(t *testing.T) {
	srv, db := newTestServer(t)
	cookie := login(t, srv, "alice", "alice-password")
	page := getWithCookie(t, srv, "/settings/security", cookie)
	cookie = sessionCookieOr(page.Result(), cookie)

	rec := postForm(t, srv, "/settings/totp/start", cookie,
		url.Values{"csrf_token": {extractCSRF(t, page.Body.String())}, "password": {"wrong-password"}}, "")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("start TOTP with a wrong password = %d, want 303", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "user-select-all") {
		t.Error("the enrollment secret was disclosed without the password")
	}
	user, err := db.UserByLogin(context.Background(), "alice")
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if user.TOTPSecret != "" {
		t.Error("a pending TOTP secret was stored without the password")
	}
}

// TestTOTPConfirmNeedsTheSessionThatStartedSetup checks that an unfinished
// enrollment cannot be read or completed by a session that never gave the
// password, while the session that did may still retry a mistyped code.
func TestTOTPConfirmNeedsTheSessionThatStartedSetup(t *testing.T) {
	srv, db := newTestServer(t)
	owner := login(t, srv, "alice", "alice-password")
	other := login(t, srv, "alice", "alice-password")

	page := getWithCookie(t, srv, "/settings/security", owner)
	owner = sessionCookieOr(page.Result(), owner)
	token := extractCSRF(t, page.Body.String())
	rec := postForm(t, srv, "/settings/totp/start", owner,
		url.Values{"csrf_token": {token}, "password": {"alice-password"}}, "")
	owner = sessionCookieOr(rec.Result(), owner)
	const marker = `user-select-all">`
	_, rest, found := strings.Cut(rec.Body.String(), marker)
	if !found {
		t.Fatalf("no manual setup code on the enrollment page (%d)", rec.Code)
	}
	secret, _, _ := strings.Cut(rest, "<")
	valid, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}

	page = getWithCookie(t, srv, "/settings/security", other)
	other = sessionCookieOr(page.Result(), other)
	otherToken := extractCSRF(t, page.Body.String())
	for _, code := range []string{"invalid", valid} {
		rec = postForm(t, srv, "/settings/totp/confirm", other,
			url.Values{"csrf_token": {otherToken}, "code": {code}}, "")
		if rec.Code != http.StatusSeeOther || strings.Contains(rec.Body.String(), secret) {
			t.Errorf("confirm from another session with code %q = %d, want 303 without the secret", code, rec.Code)
		}
	}
	user, err := db.UserByLogin(context.Background(), "alice")
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if user.TOTPEnabled {
		t.Fatal("a session that never gave the password enabled 2FA")
	}

	rec = postForm(t, srv, "/settings/totp/confirm", owner,
		url.Values{"csrf_token": {token}, "code": {"invalid"}}, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), secret) {
		t.Errorf("a mistyped code in the enrolling session = %d, want 200 with the setup form", rec.Code)
	}
}

// TestMetricsAreClosedWithoutTokenOrOptIn checks that /metrics is not served
// anonymously by default, whatever the peer address or forwarding headers,
// and that METRICS_PUBLIC restores anonymous access.
func TestMetricsAreClosedWithoutTokenOrOptIn(t *testing.T) {
	closed, _ := newTestServer(t)
	public, _ := newTestServer(t, func(c *config.Config) { c.MetricsPublic = true })

	for _, remoteAddr := range []string{"127.0.0.1:9000", "172.18.0.5:9000", "203.0.113.7:9000"} {
		for _, tc := range []struct {
			srv  *Server
			want int
		}{{closed, http.StatusForbidden}, {public, http.StatusOK}} {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			req.RemoteAddr = remoteAddr
			rec := httptest.NewRecorder()
			tc.srv.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("GET /metrics from %s (public=%v) = %d, want %d",
					remoteAddr, tc.srv == public, rec.Code, tc.want)
			}
		}
	}
}

// TestRegeneratingAPIKeyRequiresSecondFactorWhenEnabled checks that, once 2FA
// is on, the password alone no longer mints an API key.
func TestRegeneratingAPIKeyRequiresSecondFactorWhenEnabled(t *testing.T) {
	srv, _ := newTestServer(t)
	secret, cookie := enrollTOTP(t, srv, login(t, srv, "alice", "alice-password"))

	regenerate := func(form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		page := getWithCookie(t, srv, "/dashboard", cookie)
		cookie = sessionCookieOr(page.Result(), cookie)
		form.Set("csrf_token", extractCSRF(t, page.Body.String()))
		rec := postForm(t, srv, "/regenerate-api-key", cookie, form, "")
		cookie = sessionCookieOr(rec.Result(), cookie)
		return rec
	}

	if rec := regenerate(url.Values{"password": {"alice-password"}}); rec.Code != http.StatusSeeOther ||
		strings.Contains(rec.Body.String(), `id="apiKeyValue"`) {
		t.Fatalf("regenerate without a code = %d, want 303 and no key", rec.Code)
	}
	// The enrollment step is spent; the next step is inside the accepted window.
	next, err := totp.GenerateCode(secret, time.Now().Add(30*time.Second))
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	if rec := regenerate(url.Values{"password": {"alice-password"}, "code": {next}}); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `id="apiKeyValue"`) {
		t.Fatalf("regenerate with password and code = %d, want 200 with a key", rec.Code)
	}
}
