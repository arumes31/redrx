package config

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clearEnv unsets every variable Load reads, so one test cannot leak into
// another through the process environment.
func clearEnv(t *testing.T) {
	t.Helper()
	// Every variable Load reads is listed, so a value in the tester's own
	// environment cannot leak into a defaults assertion.
	for _, k := range []string{
		"SECRET_KEY", "FLASK_DEBUG", "REDRX_DEBUG", "DATABASE_URL", "BASE_DOMAIN",
		"BLOCKED_DOMAINS", "BLOCKED_DOMAINS_PATH", "EXPIRY_HOURS", "SHORT_CODE_LENGTH",
		"DEFAULT_QR_COLOR", "DEFAULT_QR_BACKGROUND", "GEOIP_DB_PATH",
		"PHISHING_LIST_URLS", "PHISHING_CHECK_INTERVAL", "PHISHING_REMOVE_INTERVAL",
		"ENABLE_PHISHING_CHECK", "ENABLE_AUTO_REMOVE_PHISHING",
		"DISABLE_ANONYMOUS_CREATE", "DISABLE_REGISTRATION", "USE_CLOUDFLARE",
		"ANONYMIZE_LOGS", "ENABLE_SEO", "SEO_DOMAIN", "TRUSTED_PROXIES",
		"ANONYMOUS_POW_DIFFICULTY", "ENABLE_CONSENT_BANNER", "HONOR_DO_NOT_TRACK",
		"RATELIMIT_DEFAULT", "RATELIMIT_STORAGE_URL", "RATELIMIT_LOGIN",
		"RATELIMIT_REGISTER", "RATELIMIT_AUTH", "RATELIMIT_API", "RATELIMIT_CREATE",
		"RATELIMIT_REDIRECT", "RATELIMIT_LOGIN_ACCOUNT", "METRICS_TOKEN", "ALLOW_WEAK_SECRET_KEY",
		"LISTEN_ADDR", "MAXMIND_LICENSE_KEY",
	} {
		t.Setenv(k, "")
	}
	// t.Setenv cannot unset, so clear by setting empty and rely on Load
	// treating empty SECRET_KEY as missing.
}

// TestSecretKeyRequiredInProduction guards the documented rule that the service
// must refuse to start without an explicit key outside debug mode.
func TestSecretKeyRequiredInProduction(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "")
	t.Setenv("REDRX_DEBUG", "false")

	if _, err := Load(); err == nil {
		t.Fatal("Load succeeded without SECRET_KEY in production mode")
	} else if !strings.Contains(err.Error(), "SECRET_KEY") {
		t.Errorf("error = %v, want it to name SECRET_KEY", err)
	}
}

func TestSecretKeyFallsBackOnlyInDebug(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "")
	t.Setenv("REDRX_DEBUG", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load in debug mode: %v", err)
	}
	if len(cfg.SecretKey) == 0 {
		t.Error("debug mode did not supply a fallback SECRET_KEY")
	}
	// A static key keeps sessions valid across restarts, which is the point.
	cfg2, err := Load()
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if string(cfg.SecretKey) != string(cfg2.SecretKey) {
		t.Error("the debug fallback key is not stable across restarts")
	}
}

// TestLegacyFlaskDebugStillWorks keeps existing deployments that set
// FLASK_DEBUG from silently losing debug mode.
func TestLegacyFlaskDebugStillWorks(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "")
	t.Setenv("FLASK_DEBUG", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load with FLASK_DEBUG=true: %v", err)
	}
	if !cfg.Debug {
		t.Error("FLASK_DEBUG=true did not enable debug mode")
	}
}

func TestDefaultsMatchPreviousDeployment(t *testing.T) {
	clearEnv(t)
	// The BASE_DOMAIN default under test is the placeholder, which Load refuses
	// outside debug, so observe it in debug mode.
	t.Setenv("REDRX_DEBUG", "true")
	t.Setenv("SECRET_KEY", "a-key")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"BaseDomain", cfg.BaseDomain, "short.example.com"},
		{"ExpiryHours", cfg.ExpiryHours, 24},
		{"ShortCodeLength", cfg.ShortCodeLength, 6},
		{"DefaultQRColor", cfg.DefaultQRColor, "black"},
		{"DefaultQRBG", cfg.DefaultQRBG, "white"},
		{"EnablePhishingCheck", cfg.EnablePhishingCheck, true},
		{"EnableAutoRemovePhish", cfg.EnableAutoRemovePhish, false},
		{"DisableRegistration", cfg.DisableRegistration, false},
		{"DisableAnonymousCreate", cfg.DisableAnonymousCreate, false},
		{"UseCloudflare", cfg.UseCloudflare, false},
		{"ExpiredLinkRetentionDays", cfg.ExpiredLinkRetentionDays, 30},
		{"EnableSEO", cfg.EnableSEO, false},
		{"EnableConsentBanner", cfg.EnableConsentBanner, false},
		{"HonorDoNotTrack", cfg.HonorDoNotTrack, true},
		{"AnonymousPoWDifficulty", cfg.AnonymousPoWDifficulty, 16},
		{"SEODomain", cfg.SEODomain, "redrx.eu"},
		{"RateLimitDefault", cfg.RateLimitDefault, "200 per day;50 per hour"},
		{"RateLimitStorageURI", cfg.RateLimitStorageURI, "memory://"},
		{"PhishingCheckInterval", cfg.PhishingCheckInterval, 24},
		{"Listen", cfg.Listen, ":5000"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}

	if !strings.HasPrefix(cfg.DatabaseURL, "sqlite:///") {
		t.Errorf("DatabaseURL = %q, want the SQLite fallback", cfg.DatabaseURL)
	}
	baseDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if want := filepath.Join(baseDir, "data", "blocked_domains.txt"); cfg.BlockedDomainsPath != want {
		t.Errorf("BlockedDomainsPath = %q, want %q", cfg.BlockedDomainsPath, want)
	}
}

// TestBlockedDomainsPathOverrideIsPreserved ensures migration never changes an
// operator-selected blocklist location.
func TestBlockedDomainsPathOverrideIsPreserved(t *testing.T) {
	clearEnv(t)
	t.Setenv("REDRX_DEBUG", "true")
	t.Setenv("SECRET_KEY", "a-key")
	t.Setenv("BLOCKED_DOMAINS_PATH", "/srv/redrx/blocklist.txt")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.BlockedDomainsPath != "/srv/redrx/blocklist.txt" {
		t.Errorf("BlockedDomainsPath = %q, want the explicit override", cfg.BlockedDomainsPath)
	}
}

// TestBlockedDomainsPathMigratesLegacyDefault protects blocklist data created
// before the writable data-directory default was introduced.
func TestBlockedDomainsPathMigratesLegacyDefault(t *testing.T) {
	clearEnv(t)
	t.Setenv("REDRX_DEBUG", "true")
	t.Setenv("SECRET_KEY", "a-key")
	t.Chdir(t.TempDir())

	legacyPath := "blocked_domains.txt"
	const contents = "legacy.example\n"
	if err := os.WriteFile(legacyPath, []byte(contents), 0o600); err != nil {
		t.Fatalf("write legacy blocklist: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	wantPath, err := filepath.Abs(filepath.Join("data", "blocked_domains.txt"))
	if err != nil {
		t.Fatalf("resolve expected blocklist path: %v", err)
	}
	if cfg.BlockedDomainsPath != wantPath {
		t.Errorf("BlockedDomainsPath = %q, want migrated path %q", cfg.BlockedDomainsPath, wantPath)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read migrated blocklist: %v", err)
	}
	if string(got) != contents {
		t.Errorf("migrated blocklist = %q, want %q", got, contents)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Errorf("legacy blocklist still exists after migration: %v", err)
	}
}

// TestBlockedDomainsPathFallsBackToLegacy keeps the configured checker usable
// when the writable data location cannot be created during an upgrade.
func TestBlockedDomainsPathFallsBackToLegacy(t *testing.T) {
	clearEnv(t)
	t.Setenv("REDRX_DEBUG", "true")
	t.Setenv("SECRET_KEY", "a-key")
	t.Chdir(t.TempDir())

	legacyPath, err := filepath.Abs("blocked_domains.txt")
	if err != nil {
		t.Fatalf("resolve legacy blocklist path: %v", err)
	}
	if err := os.WriteFile(legacyPath, []byte("legacy.example\n"), 0o600); err != nil {
		t.Fatalf("write legacy blocklist: %v", err)
	}
	if err := os.WriteFile("data", []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("block data directory creation: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.BlockedDomainsPath != legacyPath {
		t.Errorf("BlockedDomainsPath = %q, want legacy fallback %q", cfg.BlockedDomainsPath, legacyPath)
	}
	if _, err := os.Stat(legacyPath); err != nil {
		t.Errorf("legacy blocklist was not preserved: %v", err)
	}
}

// TestEmptyEnvVarFallsBackToDefault covers the compose pattern
// `- BASE_DOMAIN=${BASE_DOMAIN}`, which sets the variable to the empty string
// when the operator has not defined it.
func TestEmptyEnvVarFallsBackToDefault(t *testing.T) {
	clearEnv(t)
	// The BASE_DOMAIN default under test is the placeholder, which Load refuses
	// outside debug, so observe it in debug mode.
	t.Setenv("REDRX_DEBUG", "true")
	t.Setenv("SECRET_KEY", "a-key")
	t.Setenv("BASE_DOMAIN", "")
	t.Setenv("RATELIMIT_DEFAULT", "   ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.BaseDomain != "short.example.com" {
		t.Errorf("BaseDomain = %q, want the default when the variable is empty", cfg.BaseDomain)
	}
	if cfg.RateLimitDefault != "200 per day;50 per hour" {
		t.Errorf("RateLimitDefault = %q, want the default when the variable is blank", cfg.RateLimitDefault)
	}
}

func TestBlockedDomainsAreNormalised(t *testing.T) {
	clearEnv(t)
	// Load refuses to start on the placeholder BASE_DOMAIN outside debug.
	t.Setenv("BASE_DOMAIN", "links.example.org")
	t.Setenv("SECRET_KEY", "a-key")
	t.Setenv("BLOCKED_DOMAINS", " Evil.COM , spam.example ,, ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"evil.com", "spam.example"}
	if len(cfg.BlockedDomains) != len(want) {
		t.Fatalf("BlockedDomains = %v, want %v", cfg.BlockedDomains, want)
	}
	for i := range want {
		if cfg.BlockedDomains[i] != want[i] {
			t.Errorf("BlockedDomains[%d] = %q, want %q", i, cfg.BlockedDomains[i], want[i])
		}
	}
}

func TestCanonicalHostStripsScheme(t *testing.T) {
	cases := map[string]string{
		"short.example.com":          "short.example.com",
		"https://short.example.com":  "short.example.com",
		"http://short.example.com/":  "short.example.com",
		"localhost:5000":             "localhost:5000",
		"https://short.example.com/": "short.example.com",
	}
	for in, want := range cases {
		c := &Config{BaseDomain: in}
		if got := c.CanonicalHost(); got != want {
			t.Errorf("CanonicalHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShortURL(t *testing.T) {
	c := &Config{BaseDomain: "https://short.example.com"}
	if got := c.ShortURL("ABC123"); got != "https://short.example.com/ABC123" {
		t.Errorf("ShortURL = %q", got)
	}
}

// TestPlaceholderBaseDomainRejectedInProduction guards against shipping the
// example host. canonicalDomain 301s every request to BASE_DOMAIN, so booting
// with the placeholder sends every short link to a domain the operator does not
// control — and a 301 is cached, so it outlives the misconfiguration.
func TestPlaceholderBaseDomainRejectedInProduction(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "a-real-key")
	t.Setenv("REDRX_DEBUG", "false")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted the placeholder BASE_DOMAIN in production mode")
	} else if !strings.Contains(err.Error(), "BASE_DOMAIN") {
		t.Errorf("error = %v, want it to name BASE_DOMAIN", err)
	}

	// A real host boots.
	t.Setenv("BASE_DOMAIN", "links.example.org")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load with a real BASE_DOMAIN: %v", err)
	}
	if cfg.BaseDomain != "links.example.org" {
		t.Errorf("BaseDomain = %q", cfg.BaseDomain)
	}
}

// TestTrustedProxyChain covers the deployed topology: Cloudflare -> nginx -> app.
// The peer is nginx, and X-Forwarded-For arrives as "<client>, <cloudflare edge>",
// so the rightmost entry is an edge address rather than the visitor.
func TestTrustedProxyChain(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "k")
	t.Setenv("BASE_DOMAIN", "links.example.org")
	t.Setenv("TRUSTED_PROXIES", "172.18.0.0/16,127.0.0.1")
	t.Setenv("USE_CLOUDFLARE", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if !cfg.IsTrustedProxy("172.18.0.5:41234") {
		t.Error("nginx on the compose network should be trusted")
	}
	if cfg.IsTrustedProxy("203.0.113.9:1234") {
		t.Error("an arbitrary internet peer must not be trusted")
	}

	const nginx = "172.18.0.5"
	// With Cloudflare in front, CF-Connecting-IP names the real visitor.
	if got := cfg.ClientIPFromForwarded(nginx, "198.51.100.7, 172.71.1.1", "198.51.100.7"); got != "198.51.100.7" {
		t.Errorf("client = %q, want the CF-Connecting-IP value", got)
	}

	// Without the Cloudflare header, and with the edge range not configured,
	// the last hop is indistinguishable from a client — so it is returned. This
	// is the documented reason a Cloudflare deployment must either set
	// USE_CLOUDFLARE=true or list Cloudflare's ranges in TRUSTED_PROXIES;
	// otherwise every visitor buckets under a few edge addresses.
	cfg.UseCloudflare = false
	if got := cfg.ClientIPFromForwarded(nginx, "198.51.100.7, 172.71.1.1", ""); got != "172.71.1.1" {
		t.Errorf("client = %q; with no CF header and no edge range configured "+
			"the last hop is all we can identify", got)
	}

	// Listing the edge range as trusted makes the walk skip it.
	cfg.TrustedProxies = append(cfg.TrustedProxies, mustCIDR(t, "172.71.0.0/16"))
	if got := cfg.ClientIPFromForwarded(nginx, "198.51.100.7, 172.71.1.1", ""); got != "198.51.100.7" {
		t.Errorf("client = %q, want 198.51.100.7 after skipping the trusted hop", got)
	}
}

// TestNonPositiveIntsFallBackToDefault covers a zero or negative EXPIRY_HOURS /
// SHORT_CODE_LENGTH, which must not reach link generation.
func TestNonPositiveIntsFallBackToDefault(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "k")
	t.Setenv("BASE_DOMAIN", "links.example.org")
	t.Setenv("EXPIRY_HOURS", "0")
	t.Setenv("SHORT_CODE_LENGTH", "-4")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ExpiryHours != 24 {
		t.Errorf("ExpiryHours = %d, want the default 24 for a non-positive value", cfg.ExpiryHours)
	}
	if cfg.ShortCodeLength != 6 {
		t.Errorf("ShortCodeLength = %d, want the default 6 for a non-positive value", cfg.ShortCodeLength)
	}

	// A valid positive value is still honoured.
	t.Setenv("EXPIRY_HOURS", "48")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ExpiryHours != 48 {
		t.Errorf("ExpiryHours = %d, want 48", cfg.ExpiryHours)
	}
}

// TestForwardedChainCapped covers an implausibly long X-Forwarded-For: padding
// cannot hide the address the proxy added, and the walk over it is bounded.
func TestForwardedChainCapped(t *testing.T) {
	c := &Config{TrustedProxies: []*net.IPNet{mustCIDR(t, "10.0.0.0/8")}}
	padding := strings.Repeat("203.0.113.1, ", maxForwardedHops+5)
	if got := c.ClientIPFromForwarded("10.0.0.1", padding+"198.51.100.7", ""); got != "198.51.100.7" {
		t.Errorf("client = %q, want the hop the proxy added", got)
	}
	trusted := strings.Repeat("10.0.0.2, ", maxForwardedHops+5)
	if got := c.ClientIPFromForwarded("10.0.0.1", "198.51.100.7, "+trusted+"10.0.0.2", ""); got != "" {
		t.Errorf("client = %q, want the peer fallback past the cap", got)
	}
}

// TestUnreadableRetentionKeepsLinks: a typo must not delete anything.
func TestUnreadableRetentionKeepsLinks(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "k")
	t.Setenv("BASE_DOMAIN", "links.example.org")
	for value, want := range map[string]int{"": 30, "7": 7, "0": 0, "-1": 0, "never": 0, "30d": 0} {
		t.Setenv("EXPIRED_LINK_RETENTION_DAYS", value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.ExpiredLinkRetentionDays != want {
			t.Errorf("%q = %d days, want %d", value, cfg.ExpiredLinkRetentionDays, want)
		}
	}
}

// TestCloudflareHeaderNeedsCloudflare checks that CF-Connecting-IP counts only on
// requests that came through Cloudflare. Anyone who can reach the origin directly
// can send the header too.
func TestCloudflareHeaderNeedsCloudflare(t *testing.T) {
	if len(cloudflareRanges) != 22 {
		t.Fatalf("%d Cloudflare ranges were parsed, want 22", len(cloudflareRanges))
	}
	const visitor, forged = "198.51.100.7", "192.0.2.99"
	local := []*net.IPNet{mustCIDR(t, "172.18.0.0/16")}
	everything := []*net.IPNet{mustCIDR(t, "0.0.0.0/0"), mustCIDR(t, "::/0")}
	for name, c := range map[string]struct {
		trusted             []*net.IPNet
		peer, xff, cf, want string
	}{
		"Cloudflare, proxy":                 {local, "172.18.0.5", visitor + ", 172.71.1.1", visitor, visitor},
		"Cloudflare over IPv6, proxy":       {local, "172.18.0.5", visitor + ", 2a06:98c0::1", visitor, visitor},
		"Cloudflare, two proxies":           {local, "172.18.0.5", visitor + ", 172.71.1.1, 172.18.0.9", visitor, visitor},
		"Cloudflare, proxy sending only it": {local, "172.18.0.5", "172.71.1.1", visitor, visitor},
		"Cloudflare without a proxy":        {cloudflareRanges, "172.71.1.1", visitor, visitor, visitor},
		"tunnel":                            {local, "172.18.0.5", visitor, visitor, visitor},
		"tunnel, every peer trusted":        {everything, "172.18.0.5", visitor, visitor, visitor},
		"proxy without X-Forwarded-For":     {local, "172.18.0.5", "", visitor, visitor},
		"padding sent through Cloudflare":   {local, "172.18.0.5", strings.Repeat("junk, ", 50) + visitor + ", 172.71.1.1", visitor, visitor},
		"tunnel, proxy":                     {local, "172.18.0.5", visitor + ", 10.0.0.7", visitor, visitor},
		"tunnel on the host, proxy":         {local, "172.18.0.5", visitor + ", 127.0.0.1", visitor, visitor},
		"tunnel, everything trusted, junk":  {everything, "172.18.0.5", "junk, " + visitor, visitor, visitor},
		"local visitor, no Cloudflare":      {local, "172.18.0.5", "192.168.1.5", "", "192.168.1.5"},
		"direct through a tunnel's proxy":   {local, "172.18.0.5", forged + ", " + visitor + ", 10.0.0.7", forged, visitor},
		"direct, header forged":             {local, "172.18.0.5", visitor, forged, visitor},
		"direct, both headers forged":       {local, "172.18.0.5", forged + ", 172.71.1.1, " + visitor, forged, visitor},
		"Cloudflare, header missing":        {local, "172.18.0.5", visitor + ", 172.71.1.1", "", visitor},
		"Cloudflare, header not an address": {local, "172.18.0.5", visitor + ", 172.71.1.1", "junk", visitor},
	} {
		cfg := &Config{UseCloudflare: true, TrustedProxies: c.trusted}
		if got := cfg.ClientIPFromForwarded(c.peer, c.xff, c.cf); got != c.want {
			t.Errorf("%s: client = %q, want %q", name, got, c.want)
		}
	}
}

func TestUntrustedPeerIsNeverTrusted(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "k")
	t.Setenv("BASE_DOMAIN", "links.example.org")
	// No TRUSTED_PROXIES at all: the default must be to trust nothing, or the
	// rate-limit key becomes client-controlled.
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.IsTrustedProxy("10.0.0.1:1234") || cfg.IsTrustedProxy("127.0.0.1:1234") {
		t.Error("no proxy should be trusted when TRUSTED_PROXIES is unset")
	}
}

func TestTrustedProxiesRejectsGarbage(t *testing.T) {
	clearEnv(t)
	t.Setenv("SECRET_KEY", "k")
	t.Setenv("BASE_DOMAIN", "links.example.org")
	t.Setenv("TRUSTED_PROXIES", "not-an-ip")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted an invalid TRUSTED_PROXIES entry")
	}
}

func mustCIDR(t *testing.T, s string) *net.IPNet {
	t.Helper()
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatalf("ParseCIDR(%q): %v", s, err)
	}
	return n
}

// TestPlaceholderSecretKeyRejectedInProduction: a SECRET_KEY copied from the
// docs is public, and anyone holding it can sign a session for any user.
func TestPlaceholderSecretKeyRejectedInProduction(t *testing.T) {
	clearEnv(t)
	t.Setenv("REDRX_DEBUG", "false")
	t.Setenv("BASE_DOMAIN", "links.example.org")

	for _, secret := range []string{
		"your-production-cryptographic-secret",
		"$(openssl rand -hex 32)",
		"your_secret_key_here",
		"dev-secret-key-change-in-prod",
	} {
		t.Setenv("SECRET_KEY", secret)
		t.Setenv("ALLOW_WEAK_SECRET_KEY", "")
		if _, err := Load(); err == nil {
			t.Errorf("Load accepted the published SECRET_KEY %q in production mode", secret)
		} else if !strings.Contains(err.Error(), "SECRET_KEY") {
			t.Errorf("error = %v, want it to name SECRET_KEY", err)
		}

		// The explicit escape hatch lets an existing deployment boot while it plans
		// a rotation (which invalidates stored TOTP secrets).
		t.Setenv("ALLOW_WEAK_SECRET_KEY", "true")
		if _, err := Load(); err != nil {
			t.Errorf("Load(%q) with ALLOW_WEAK_SECRET_KEY: %v", secret, err)
		}
	}
}

func TestShortSecretKeyWarns(t *testing.T) {
	clearEnv(t)
	t.Setenv("REDRX_DEBUG", "false")
	t.Setenv("BASE_DOMAIN", "links.example.org")

	t.Setenv("SECRET_KEY", "short-key")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load with a short key: %v", err)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("a short SECRET_KEY produced no warning")
	}

	t.Setenv("SECRET_KEY", strings.Repeat("ab", 16))
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load with a 32-character key: %v", err)
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("a 32-character key warned: %v", cfg.Warnings)
	}
}
