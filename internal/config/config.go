// Package config loads runtime configuration from the environment.
//
// Every variable name and default matches the previous Python deployment so
// existing .env files and compose stacks keep working unchanged.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type Config struct {
	Debug     bool
	SecretKey []byte

	DatabaseURL   string
	MaxUploadSize int64

	BaseDomain       string
	BlockedDomains   []string
	ExpiryHours      int
	ShortCodeLength  int
	DefaultQRColor   string
	DefaultQRBG      string
	GeoIPDBPath      string
	PhishingListURLs []string

	BlockedDomainsPath     string
	PhishingCheckInterval  int
	EnablePhishingCheck    bool
	EnableAutoRemovePhish  bool
	PhishingRemoveInterval int

	// TrustedProxies lists the peer addresses and CIDR blocks whose
	// X-Forwarded-* and CF-* headers are believed. Empty means trust none.
	TrustedProxies []*net.IPNet

	DisableAnonymousCreate bool
	DisableRegistration    bool
	UseCloudflare          bool
	AnonymizeLogs          bool
	EnableSEO              bool
	EnableConsentBanner    bool
	HonorDoNotTrack        bool
	AnonymousPoWDifficulty int
	// ClickRetentionDays deletes click analytics older than this many days.
	// Zero keeps them until their link is deleted.
	ClickRetentionDays int
	// ExpiredLinkRetentionDays deletes anonymous links this many days after they
	// expired. Zero keeps them.
	ExpiredLinkRetentionDays int
	SEODomain                string

	RateLimitDefault    string
	RateLimitStorageURI string
	RateLimitLogin      string
	// RateLimitLoginAccount is the login budget one client has per account, in
	// addition to the per-IP RateLimitLogin. All clients together get ten times
	// as much.
	RateLimitLoginAccount string
	// RateLimitLinkUnlock is the per-link budget for password attempts on a
	// protected link, in addition to the per-IP RateLimitAuth.
	RateLimitLinkUnlock string
	RateLimitRegister   string
	RateLimitAuth       string
	RateLimitAPI        string
	RateLimitCreate     string
	RateLimitRedirect   string

	// MetricsToken, when set, is the bearer token /metrics requires.
	MetricsToken string
	// MetricsPublic serves /metrics without a token. Off by default: without a
	// token or this opt-in, /metrics answers 403.
	MetricsPublic bool

	Listen string

	// Warnings are non-fatal configuration problems for the caller to log once
	// a logger exists.
	Warnings []string
}

// env reads a variable, treating an empty value as absent. Compose files
// interpolate an unset variable to the empty string (`- BASE_DOMAIN=${BASE_DOMAIN}`),
// and taking that literally would blank out settings the operator never
// intended to override.
func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return def
}

func envBool(key string, def bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "t", "yes", "y":
		return true
	case "false", "0", "f", "no", "n":
		return false
	}
	return def
}

func envInt(key string, def int) int {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

// envPositiveInt is envInt for settings that must be positive, so a zero or
// negative value in the environment falls back to the default rather than
// reaching link generation where a length or expiry of 0 makes no sense.
func envPositiveInt(key string, def int) int {
	if n := envInt(key, def); n > 0 {
		return n
	}
	return def
}

// envList splits a comma-separated variable, trimming and dropping empties.
func envList(key, def string) []string {
	raw := env(key, def)
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// blockedDomainsPath preserves an existing legacy blocklist while moving the
// default to the writable data directory. Explicit configuration is untouched.
func blockedDomainsPath(baseDir string) string {
	if configured := strings.TrimSpace(os.Getenv("BLOCKED_DOMAINS_PATH")); configured != "" {
		return configured
	}

	currentPath := filepath.Join(baseDir, "data", "blocked_domains.txt")
	if _, err := os.Stat(currentPath); err == nil {
		return currentPath
	}

	legacyPath := filepath.Join(baseDir, "blocked_domains.txt")
	if _, err := os.Stat(legacyPath); err != nil {
		return currentPath
	}
	if err := os.MkdirAll(filepath.Dir(currentPath), 0o750); err != nil {
		return legacyPath
	}
	if err := os.Rename(legacyPath, currentPath); err == nil {
		return currentPath
	}
	// Another process may have completed the same migration concurrently.
	if _, err := os.Stat(currentPath); err == nil {
		return currentPath
	}
	return legacyPath
}

// placeholderBaseDomain is the example value shipped in the Dockerfile; it is
// never a host anyone actually serves from.
const placeholderBaseDomain = "short.example.com"

// minSecretKeyLen is the shortest SECRET_KEY accepted without a warning: 32
// characters, what `openssl rand -hex 16` produces.
const minSecretKeyLen = 32

// placeholderSecrets are example values from this project's documentation and
// common copy-paste defaults. Anyone can sign cookies with them.
var placeholderSecrets = []string{
	"dev-secret-key-do-not-use-in-production",
	"your-production-cryptographic-secret",
	// Compose does not run commands in .env, so this example became the key.
	"$(openssl rand -hex 32)",
	"your_secret_key_here",
	"dev-secret-key-change-in-prod",
	"dev-secret",
	"secret",
	"changeme",
	"change-me",
	"your-secret-key",
	"secret-key",
}

func isPlaceholderSecret(secret string) bool {
	for _, p := range placeholderSecrets {
		if strings.EqualFold(secret, p) {
			return true
		}
	}
	return false
}

// maxForwardedHops caps how many entries of X-Forwarded-For are parsed, so a
// client cannot pad the header without bound.
const maxForwardedHops = 20

// cloudflareRanges are the addresses Cloudflare connects from, as published on
// https://www.cloudflare.com/ips/ and checked on 2026-12-25. Until a new range is
// added here, TRUSTED_PROXIES can name it.
var cloudflareRanges, _ = parseTrustedProxies(strings.Fields(`
	173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22 141.101.64.0/18
	108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22 198.41.128.0/17
	162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13 131.0.72.0/22
	2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32 2405:8100::/32
	2a06:98c0::/29 2c0f:f248::/32`))

// Load reads configuration from the environment and validates it.
func Load() (*Config, error) {
	baseDir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("determine working directory: %w", err)
	}

	expiredLinkDays := 30
	if v := os.Getenv("EXPIRED_LINK_RETENTION_DAYS"); v != "" {
		// Unlike elsewhere, a value that is not a number does not mean the default:
		// that would delete links the operator may have wanted to keep.
		expiredLinkDays = max(envInt("EXPIRED_LINK_RETENTION_DAYS", 0), 0)
	}

	c := &Config{
		Debug:         envBool("FLASK_DEBUG", false) || envBool("REDRX_DEBUG", false),
		MaxUploadSize: 1 * 1024 * 1024,

		BaseDomain:      env("BASE_DOMAIN", placeholderBaseDomain),
		ExpiryHours:     envPositiveInt("EXPIRY_HOURS", 24),
		ShortCodeLength: envPositiveInt("SHORT_CODE_LENGTH", 6),
		DefaultQRColor:  env("DEFAULT_QR_COLOR", "black"),
		DefaultQRBG:     env("DEFAULT_QR_BACKGROUND", "white"),
		GeoIPDBPath:     env("GEOIP_DB_PATH", filepath.Join(baseDir, "GeoLite2-Country.mmdb")),

		PhishingListURLs: envList("PHISHING_LIST_URLS",
			"https://phish.co.za/latest/phishing-domains-ACTIVE.txt"),
		BlockedDomainsPath:     blockedDomainsPath(baseDir),
		PhishingCheckInterval:  envInt("PHISHING_CHECK_INTERVAL", 24),
		EnablePhishingCheck:    envBool("ENABLE_PHISHING_CHECK", true),
		EnableAutoRemovePhish:  envBool("ENABLE_AUTO_REMOVE_PHISHING", false),
		PhishingRemoveInterval: envInt("PHISHING_REMOVE_INTERVAL", 24),

		DisableAnonymousCreate: envBool("DISABLE_ANONYMOUS_CREATE", false),
		DisableRegistration:    envBool("DISABLE_REGISTRATION", false),
		UseCloudflare:          envBool("USE_CLOUDFLARE", false),
		AnonymizeLogs:          envBool("ANONYMIZE_LOGS", false),
		EnableSEO:              envBool("ENABLE_SEO", false),
		EnableConsentBanner:    envBool("ENABLE_CONSENT_BANNER", false),
		HonorDoNotTrack:        envBool("HONOR_DO_NOT_TRACK", true),
		AnonymousPoWDifficulty: envInt("ANONYMOUS_POW_DIFFICULTY", 16),
		ClickRetentionDays:     max(envInt("CLICK_RETENTION_DAYS", 0), 0),

		ExpiredLinkRetentionDays: expiredLinkDays,

		SEODomain: env("SEO_DOMAIN", "redrx.eu"),

		RateLimitDefault:      env("RATELIMIT_DEFAULT", "200 per day;50 per hour"),
		RateLimitStorageURI:   env("RATELIMIT_STORAGE_URL", "memory://"),
		RateLimitLogin:        env("RATELIMIT_LOGIN", "10 per minute"),
		RateLimitLoginAccount: env("RATELIMIT_LOGIN_ACCOUNT", "20 per hour"),
		RateLimitLinkUnlock:   env("RATELIMIT_LINK_PASSWORD", "1000 per hour"),
		RateLimitRegister:     env("RATELIMIT_REGISTER", "5 per hour"),
		RateLimitAuth:         env("RATELIMIT_AUTH", "10 per minute"),
		RateLimitAPI:          env("RATELIMIT_API", "60 per minute"),
		RateLimitCreate:       env("RATELIMIT_CREATE", "10 per minute"),
		RateLimitRedirect:     env("RATELIMIT_REDIRECT", "100 per minute"),

		MetricsToken:  env("METRICS_TOKEN", ""),
		MetricsPublic: envBool("METRICS_PUBLIC", false),

		Listen: env("LISTEN_ADDR", ":5000"),
	}

	for _, b := range envList("BLOCKED_DOMAINS", "") {
		c.BlockedDomains = append(c.BlockedDomains, strings.ToLower(b))
	}

	// TRUSTED_PROXIES accepts addresses and CIDR blocks, e.g.
	// "10.0.0.0/8,172.18.0.1". "*" trusts any peer, which is only correct when
	// nothing but a proxy can reach the listener.
	proxies, err := parseTrustedProxies(envList("TRUSTED_PROXIES", ""))
	if err != nil {
		return nil, err
	}
	c.TrustedProxies = proxies

	c.DatabaseURL = env("DATABASE_URL", "")
	if c.DatabaseURL == "" {
		c.DatabaseURL = "sqlite:///" + filepath.Join(baseDir, "db", "shortener.db")
	}

	secret := env("SECRET_KEY", "")
	if secret == "" {
		if !c.Debug {
			return nil, errors.New("SECRET_KEY must be set in production environments for security")
		}
		// A fixed value, deliberately: generating a random one per boot would
		// silently invalidate every session on restart and make the insecure
		// default indistinguishable from a real key. Production is guarded by
		// the error above.
		secret = "dev-secret-key-do-not-use-in-production" // #nosec G101 -- documented insecure dev default
	}
	c.SecretKey = []byte(secret)

	// The key signs session cookies and derives the keys protecting TOTP
	// secrets and recovery codes, so a guessable one hands out every account.
	// A published placeholder is refused outright. A merely short key only
	// warns: rotating SECRET_KEY invalidates every stored TOTP secret, so
	// forcing it on upgrade would lock 2FA users out.
	if !c.Debug {
		if isPlaceholderSecret(secret) && !envBool("ALLOW_WEAK_SECRET_KEY", false) {
			return nil, errors.New("SECRET_KEY is a published placeholder value; generate a real one, " +
				"e.g. openssl rand -hex 32 (set ALLOW_WEAK_SECRET_KEY=true to override)")
		}
		if len(secret) < minSecretKeyLen {
			c.Warnings = append(c.Warnings, fmt.Sprintf(
				"SECRET_KEY is shorter than %d characters; generate a stronger one, e.g. openssl rand -hex 32. "+
					"Note that rotating it invalidates sessions, stored TOTP secrets and recovery codes",
				minSecretKeyLen))
		}
	}

	if c.AnonymousPoWDifficulty < 0 || c.AnonymousPoWDifficulty > 28 {
		return nil, errors.New("ANONYMOUS_POW_DIFFICULTY must be between 0 and 28")
	}

	// The Dockerfile bakes in the placeholder and the ghcr compose file passes
	// ${BASE_DOMAIN}, which interpolates to empty when unset. Left unnoticed,
	// canonicalDomain 301s every short link to a domain the operator does not
	// own — and browsers and CDNs cache a 301, so it outlives the fix.
	if !c.Debug && c.BaseDomain == placeholderBaseDomain {
		return nil, errors.New("BASE_DOMAIN is still " + placeholderBaseDomain +
			"; set it to the host this instance serves, or every link will redirect off-site")
	}

	return c, nil
}

// parseTrustedProxies turns the configured entries into networks. A bare
// address becomes a single-host network so both forms compare the same way.
func parseTrustedProxies(entries []string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, raw := range entries {
		e := strings.TrimSpace(raw)
		switch {
		case e == "":
			continue
		case e == "*":
			// Trust every peer. Correct only when the listener is unreachable
			// except through a proxy.
			_, all4, _ := net.ParseCIDR("0.0.0.0/0")
			_, all6, _ := net.ParseCIDR("::/0")
			out = append(out, all4, all6)
		case strings.Contains(e, "/"):
			_, network, err := net.ParseCIDR(e)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES: %q is not a valid CIDR block: %w", e, err)
			}
			out = append(out, network)
		default:
			ip := net.ParseIP(e)
			if ip == nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES: %q is not a valid IP address or CIDR block", e)
			}
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
		}
	}
	return out, nil
}

// IsTrustedProxy reports whether headers from this peer may be believed.
func (c *Config) IsTrustedProxy(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	return ip != nil && inRanges(ip, c.TrustedProxies)
}

func inRanges(ip net.IP, ranges []*net.IPNet) bool {
	return slices.ContainsFunc(ranges, func(n *net.IPNet) bool { return n.Contains(ip) })
}

// ClientIPFromForwarded resolves the originating client address from a chain of
// proxies. The caller must already have established that peer, the address that
// connected to this server, is trusted. An empty result means the chain does not
// name a client.
//
// The typical deployment is Cloudflare -> nginx -> app, which is two hops. In
// that shape X-Forwarded-For arrives as "<client>, <cloudflare edge>", so the
// rightmost entry is an edge address, not the visitor: taking it would collapse
// the whole internet into the handful of Cloudflare IPs serving this zone and
// make every per-IP rate limit effectively global.
//
// The chain is therefore walked from the peer to the left, skipping configured
// proxies, and the first address that is not one is the client. With
// USE_CLOUDFLARE on, reaching a Cloudflare address first means that Cloudflare
// passed the request on, so its CF-Connecting-IP names the client. A visitor who
// connects to the proxy directly appears in the chain instead, and whatever that
// header says is ignored.
func (c *Config) ClientIPFromForwarded(peer, xff, cfConnectingIP string) string {
	visitor := ""
	if c.UseCloudflare {
		if ip := strings.TrimSpace(cfConnectingIP); net.ParseIP(ip) != nil {
			visitor = ip
		}
	}

	// A client can pad the header, but only to the left of what the proxies add,
	// so the walk normally ends before the padding. The cap bounds it otherwise.
	hop, rest := peer, xff
	for range maxForwardedHops {
		ip := net.ParseIP(hop)
		if ip == nil {
			break
		}
		cloudflare := c.UseCloudflare && inRanges(ip, cloudflareRanges)
		if cloudflare && visitor != "" {
			return visitor
		}
		// Cloudflare's visitors have public addresses, so a private one is another
		// hop of the operator's, such as a tunnel in front of nginx. A visitor on
		// the local network looks the same, so they can forge the header.
		internal := visitor != "" && (ip.IsPrivate() || ip.IsLoopback())
		if hop != peer && !cloudflare && !internal && !inRanges(ip, c.TrustedProxies) {
			return hop
		}
		if rest == "" {
			break
		}
		i := strings.LastIndexByte(rest, ',')
		hop, rest = strings.TrimSpace(rest[i+1:]), rest[:max(i, 0)]
	}
	// Only the operator's hops, so nothing says that Cloudflare was bypassed. A
	// Cloudflare Tunnel looks like this with TRUSTED_PROXIES=*, and so does a proxy
	// that sends no X-Forwarded-For.
	return visitor
}

// CanonicalHost strips any scheme from BaseDomain, leaving just host[:port].
func (c *Config) CanonicalHost() string {
	d := c.BaseDomain
	if i := strings.Index(d, "://"); i >= 0 {
		d = d[i+3:]
	}
	return strings.TrimSuffix(d, "/")
}

// ShortURL builds the public https URL for a short code.
func (c *Config) ShortURL(code string) string {
	return "https://" + c.CanonicalHost() + "/" + code
}
