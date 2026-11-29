<p align="center">
  <img src="./assets/readme/hero.svg" width="100%" alt="Redrx turns a long URL into a short link that is screened, counted and redirected">
</p>

<p align="center">
  <a href="https://github.com/arumes31/redrx/actions/workflows/docker-build.yml"><img src="https://img.shields.io/github/actions/workflow/status/arumes31/redrx/docker-build.yml?branch=main&style=flat-square&logo=github&label=build" alt="Build status"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/arumes31/redrx?style=flat-square&logo=go" alt="Go version">
  <img src="https://img.shields.io/badge/security-gosec%20%7C%20govulncheck%20%7C%20CodeQL-yellow?style=flat-square" alt="Security scanning">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/arumes31/redrx?style=flat-square" alt="License"></a>
</p>

<p align="center">
  <b><a href="https://redrx.eu">Live demo: redrx.eu</a></b> · <a href="#-quick-start-docker">Quick start</a> · <a href="#-rest-api">API</a> · <a href="#-configuration">Configuration</a>
</p>

**Redrx** is a self-hosted URL shortener written in Go. It ships as one ~25 MB static binary, stores links in PostgreSQL or SQLite, and uses Redis when you have it. Every redirect is checked against phishing feeds at click time, so a link whose destination turns malicious later stops working on its own.

---

## 📖 Contents

- [✨ Features](#-features)
- [🚀 Quick Start (Docker)](#-quick-start-docker)
- [🏗️ How a Redirect Works](#️-how-a-redirect-works)
- [🛠️ Tech Stack](#️-tech-stack)
- [💻 Local Development](#-local-development)
- [🔧 Configuration](#-configuration)
- [🔌 REST API](#-rest-api)
- [🛡️ Security and Hardening](#️-security-and-hardening)

---

## ✨ Features

*   🔗 **Custom Short Codes:** Fully customized or auto-generated, readable base62 short keys.
*   🔄 **Rotational Redirects:** Rotate destination traffic between multiple targets using a single short link (perfect for A/B testing or server balancing).
*   🔒 **Password Protection:** Seal individual short links with strong cryptographically-validated access passwords.
*   📅 **Scheduling & Expiration:** Set strict validity windows with `start_at` and `end_at` parameters, or automatic time-to-live (TTL) limits.
*   🎨 **Interactive QR Codes:** Auto-generate customizable SVG/PNG vector QR codes with fully custom colors targeting the short URL directly.
*   📊 **Analytics Dashboard:** Deep visualization on click counters, browser types, platforms, and real-time country detection (powered by local MaxMind GeoIP).
*   🚨 **Phishing Deterrent:** Dual-stage safety verification: cross-checks domain creation against real-time phishing databases with automated malicious link removal.
*   ⚙️ **Access Controls:** Toggle configurations to allow/restrict public registrations or anonymous short link creation.
*   📦 **Single Binary:** Templates and static assets are embedded, so deployment is one ~25 MB static binary with no runtime, interpreter, or asset directory to ship alongside it.

---

## 🚀 Quick Start (Docker)

The published image is pinned by digest, so you run exactly the build CI verified.

### Using GHCR Image (Recommended)

1. Use `docker-compose.ghcr.yml` as your template:
   ```yaml
   services:
     app:
       image: ghcr.io/arumes31/redrx:latest@sha256:0e2de80198eda6ed1b5b601d4def4dff4ce5e47c6051a81876a4ed7b5addcbc5
       ports:
         - "5000:5000"
       environment:
         - SECRET_KEY=${SECRET_KEY:?generate with openssl rand -hex 32}
         - DATABASE_URL=postgresql://redrx:${POSTGRES_PASSWORD:?}@db:5432/redrx_db
         - BASE_DOMAIN=short.yourdomain.com
   ```
   The compose file also refuses to start without `POSTGRES_PASSWORD` and `REDIS_PASSWORD`; copy `example.env` to `.env` and set them (URL-safe, e.g. `openssl rand -hex 24`).
2. Start the stack:
   ```bash
   docker compose -f docker-compose.ghcr.yml up -d
   ```

### Local Build
```bash
docker compose up --build
```
The application will boot and expose itself at `http://localhost:5000`.

<details>
<summary><b>Existing Linux bind mounts and upgrades</b></summary>

The application container runs as UID/GID `10001:10001`; it does not support
`PUID` or `PGID` overrides. A bind mount hides the ownership prepared in the
image, so existing host directories mounted at `/app/data` or `/app/db` must be
writable by that UID before the container starts:

```bash
sudo chown -R 10001:10001 /srv/redrx/data /srv/redrx/db
sudo find /srv/redrx/data /srv/redrx/db -type d -exec chmod 0750 {} \;
sudo find /srv/redrx/data /srv/redrx/db -type f -exec chmod 0640 {} \;
```

Use only the paths you actually bind mount; `/app/db` is needed for SQLite, not
the PostgreSQL setup in the supplied Compose files. Create new directories with
the correct ownership so Docker does not create them as root:

```bash
sudo install -d -o 10001 -g 10001 -m 0750 /srv/redrx/data /srv/redrx/db
```

Upgrades must also migrate an existing `blocklist_data` named volume once,
before starting the new container. Refreshes create and rename temporary files
in `/app/data`, so the mounted directory must be owned by UID/GID `10001:10001`:

```bash
# local build (docker-compose.yml, service "web")
docker compose run --rm --no-deps --user 0:0 --cap-add CHOWN \
  --entrypoint sh web -c 'chown -R 10001:10001 /app/data'

# GHCR image (docker-compose.ghcr.yml, service "app")
docker compose -f docker-compose.ghcr.yml run --rm --no-deps --user 0:0 --cap-add CHOWN \
  --entrypoint sh app -c 'chown -R 10001:10001 /app/data'
```

The GeoIP mount is read-only in the application container. If it is also a host
bind mount, its directories need execute/read permission and its database files
need read permission for UID `10001`; keep ownership with the GeoIP updater
instead of changing it to the application user.

</details>

---

## 🏗️ How a Redirect Works

Every link request undergoes security screening and database optimization before resolving:

```mermaid
graph TD
    A[User requests short code /ABC123] --> B{Code exists?}
    B -- No --> C[404 Not Found]
    B -- Yes --> D{Enabled and within its schedule?}
    D -- Disabled / expired / outside window --> E[410 Gone]
    D -- Active --> F{Password protected?}
    F -- Yes, not yet unlocked --> G[Prompt for the link password]
    G -- Invalid --> G
    G -- Valid --> H{Device-specific target?}
    F -- No --> H
    H -- iOS / Android --> I[Use the matching device URL]
    H -- Neither --> J{Rotation targets set?}
    J -- Yes --> K[Pick a rotation target at random]
    J -- No --> L[Use the main URL]
    I --> M{Destination on the blocklist?}
    K --> M
    L --> M
    M -- Blocked --> N[403 Forbidden]
    M -- Safe --> O[Record click: country, browser, platform, referrer]
    O --> P{Preview mode?}
    P -- Yes --> Q[Preview page: confirm before leaving]
    P -- No --> R[Interstitial with a 5s countdown, then navigate]
```

The destination is re-checked against the blocklist on every request, not only at creation time, so a link whose target is added to a phishing feed later stops resolving immediately.

---

## 🛠️ Tech Stack

*   **Core Backend:** Go 1.27.4, standard-library `net/http` routing and `html/template` rendering — no web framework
*   **Data Processing:** PostgreSQL via `pgx` (robust relational store), Redis (shared rate limiting & geo cache), SQLite via the pure-Go `modernc.org/sqlite` driver (resilient local fallback, no cgo)
*   **Geo-Location Engine:** MaxMind GeoLite2 country mapping with a Redis-backed lookup cache
*   **Real-time Metrics:** Integrated Prometheus endpoint handler on `/metrics` (requires `METRICS_TOKEN`, or the explicit `METRICS_PUBLIC=true` opt-in)
*   **Modern Frontend:** HTML5, CSS3 (Bootstrap 5 Dark Mode theme), custom Canvas API backdrop animations, all embedded into the binary

### Project Layout

```
cmd/redrx/            Entrypoint, logging, background blocklist refresh
internal/config/      Environment configuration
internal/store/       Database access; schema matches the previous SQLAlchemy models
internal/security/    Werkzeug-compatible password hashing
internal/session/     Signed cookie sessions and CSRF tokens
internal/ratelimit/   Flask-Limiter-compatible limit parsing, memory and Redis backends
internal/safety/      Blocked-domain and phishing-feed enforcement
internal/geo/         MaxMind lookups and IP anonymisation
internal/qr/          QR rendering with colours and logo overlay
internal/shortcode/   Short code generation and validation
internal/web/         HTTP handlers, middleware, templates and static assets
```

---

## 💻 Local Development

Requires Go 1.27.4 or newer, the minimum declared by the `go` directive in `go.mod`. Dependencies are pinned in `go.mod` and checksum-verified through `go.sum`.

### 1. Build

```bash
go mod download
go build ./cmd/redrx
```

### 2. Run

The server defaults to SQLite at `db/shortener.db`, so no external services are needed for development:

```bash
# Windows PowerShell
$env:SECRET_KEY = "dev-secret"
$env:REDRX_DEBUG = "true"
$env:BASE_DOMAIN = "localhost:5000"
go run ./cmd/redrx
```

```bash
# Linux / macOS
SECRET_KEY=dev-secret REDRX_DEBUG=true BASE_DOMAIN=localhost:5000 go run ./cmd/redrx
```

The application boots at `http://localhost:5000`. Setting `REDRX_DEBUG` (or the legacy `FLASK_DEBUG`) relaxes the canonical-domain redirect, allows a fallback `SECRET_KEY`, and drops the `Secure` flag from session cookies so plain HTTP works locally.

### 3. Tests

```bash
go test ./...              # full suite
go test -race ./...        # with the race detector
go vet ./...               # static analysis
```

The suite includes a committed SQLite fixture written by the previous Python application (`internal/store/testdata/legacy_python.db`). Tests read and write it to prove that existing databases, password hashes and timestamp formats remain compatible.

---

## 🔧 Configuration

| Category | Variable | Default | Description |
|----------|----------|---------|-------------|
| **Core** | `SECRET_KEY` | - | Strong cryptographic key for session signing and hashing. Enforced in production; documented placeholder values are refused, and keys under 32 characters log a warning. Rotating it logs everyone out and invalidates stored TOTP secrets and recovery codes. |
| **Core** | `ALLOW_WEAK_SECRET_KEY` | `false` | Escape hatch that lets an existing deployment boot with a placeholder `SECRET_KEY` while it plans a rotation. |
| **Domain & URLs** | `BASE_DOMAIN` | `short.example.com` | Base host string used when formatting shortened URLs. |
| **Domain & URLs** | `SHORT_CODE_LENGTH` | `6` | Default length of generated random base62 short codes. |
| **Domain & URLs** | `EXPIRY_HOURS` | `24` | Default link time-to-live in hours when no explicit expiration is provided. |
| **QR Codes** | `DEFAULT_QR_COLOR` | `black` | Default foreground color for QR codes (color name or hex, e.g. `#000000`). |
| **QR Codes** | `DEFAULT_QR_BACKGROUND` | `white` | Default background color for QR codes (color name or hex). |
| **Database** | `DATABASE_URL` | `sqlite:///db/shortener.db` | PostgreSQL URI (e.g. `postgresql://user:pass@host:5432/db`) or SQLite file URI fallback. |
| **GeoIP** | `MAXMIND_LICENSE_KEY` | - | Required to download the GeoIP dataset and update in background. |
| **GeoIP** | `GEOIP_DB_PATH` | `GeoLite2-Country.mmdb` | Filesystem path to the MaxMind GeoLite2-Country database file. |
| **Phishing & Safety** | `ENABLE_PHISHING_CHECK` | `true` | Enables domain protection against real-time blacklists. |
| **Phishing & Safety** | `ENABLE_AUTO_REMOVE_PHISHING` | `false` | Automatically removes links that redirect to verified phishing domains. |
| **Phishing & Safety** | `PHISHING_CHECK_INTERVAL` | `24` | Interval in hours between background phishing feed updates. |
| **Phishing & Safety** | `PHISHING_REMOVE_INTERVAL` | `24` | Interval in hours between background sweeps removing malicious links. |
| **Phishing & Safety** | `PHISHING_LIST_URLS` | Active Phishing DB URL | Comma-separated list of raw blocklist URLs fetched during phishing checks. |
| **Phishing & Safety** | `BLOCKED_DOMAINS` | - | Comma-separated list of static domains prohibited from being shortened. |
| **Phishing & Safety** | `BLOCKED_DOMAINS_PATH` | `/app/data/blocked_domains.txt` | Path to persistent text file storing custom blocked domains. |
| **Limits** | `RATELIMIT_STORAGE_URL` | `redis://redis:6379` | Rate limiting backend. Can fall back to local storage `memory://` in dev. The compose files build it from `REDIS_PASSWORD`. |
| **Limits** | `REDIS_PASSWORD` | - | Compose only, required: the password the bundled Redis is started with (`--requirepass`). Keep it URL-safe. |
| **Limits** | `RATELIMIT_DEFAULT` | `200 per day;50 per hour` | Default rate limit applied across general routes. |
| **Limits** | `RATELIMIT_CREATE` | `10 per minute` | Rate limit for short link creation requests. |
| **Limits** | `RATELIMIT_REDIRECT` | `100 per minute` | Rate limit for link redirection visits. |
| **Limits** | `RATELIMIT_API` | `60 per minute` | Rate limit for REST API endpoints. |
| **Limits** | `RATELIMIT_AUTH` | `10 per minute` | Rate limit for general authentication endpoints. |
| **Limits** | `RATELIMIT_LOGIN` | `10 per minute` | Per-IP budget for login attempts. |
| **Limits** | `RATELIMIT_LOGIN_ACCOUNT` | `20 per hour` | Per-account budget for the password and TOTP login steps, and for the password re-checks on API-key regeneration and 2FA setup/removal, in addition to the per-IP limits. |
| **Limits** | `RATELIMIT_REGISTER` | `5 per hour` | Rate limit for new user registrations. |
| **Access** | `DISABLE_ANONYMOUS_CREATE` | `false` | When true, only authenticated users can shorten links. |
| **Access** | `DISABLE_REGISTRATION` | `false` | When true, public registration routes are disabled. |
| **Abuse prevention** | `ANONYMOUS_POW_DIFFICULTY` | `16` | Proof-of-work difficulty for anonymous link creation; `0` disables it, maximum `28`. |
| **Privacy & SEO** | `ENABLE_CONSENT_BANNER` | `false` | Ask visitors for consent before recording anonymous click analytics. |
| **Privacy & SEO** | `HONOR_DO_NOT_TRACK` | `true` | Skip click analytics whenever the browser sends `DNT: 1`. |
| **Privacy & SEO** | `ANONYMIZE_LOGS` | `false` | When true, masks client IP addresses in logs. |
| **Privacy & SEO** | `ENABLE_SEO` | `false` | Enables search engine optimization tags, canonical URLs, and meta headers. |
| **Privacy & SEO** | `SEO_DOMAIN` | `redrx.eu` | Primary domain name rendered in SEO canonical metadata. |
| **Proxy** | `TRUSTED_PROXIES` | - | Peers whose `X-Forwarded-*` / `CF-*` headers are believed (IPs or CIDRs, comma separated; `*` for any). Empty means the headers are ignored. |
| **Proxy** | `USE_CLOUDFLARE` | `false` | Trust `CF-Connecting-IP` from a trusted proxy. Required for correct client IPs behind Cloudflare. |
| **Server** | `LISTEN_ADDR` | `:5000` | Address the HTTP server binds to. |
| **Server** | `METRICS_TOKEN` | - | When set, `/metrics` requires `Authorization: Bearer <token>`. Unset, `/metrics` returns `403` unless `METRICS_PUBLIC=true`. |
| **Server** | `METRICS_PUBLIC` | `false` | Serve `/metrics` without a token. Only enable it when the app port is reachable by nothing but your scraper. Ignored when `METRICS_TOKEN` is set. |
| **Server** | `REDRX_DEBUG` | `false` | Development mode. Relaxes the canonical-domain redirect and allows a fallback `SECRET_KEY`. |

### Running behind a reverse proxy

Rate limiting, analytics and the abuse controls all key off the client IP, so
redrx has to be told who is allowed to tell it what that IP is. **By default it
trusts nobody and uses the peer address**, which is correct for a directly
exposed service: a client that can set its own `X-Forwarded-For` can otherwise
pick its own rate-limit bucket and bypass every limit, including the one in
front of login.

For the common **Cloudflare → nginx → redrx** chain:

```env
TRUSTED_PROXIES=172.18.0.0/16   # nginx, as redrx sees it
USE_CLOUDFLARE=true
```

`USE_CLOUDFLARE` matters more than it looks. nginx appends the address it
received from to `X-Forwarded-For`, so the header arrives as
`<visitor>, <cloudflare-edge>` — the *last* entry is a Cloudflare server, not
your user. `CF-Connecting-IP` names the real visitor, so redrx prefers it. The
alternative is to add Cloudflare's published ranges to `TRUSTED_PROXIES`, which
lets redrx walk back past them; without one of the two, every visitor on the
internet shares the handful of buckets belonging to the edge servers.

Rate limits use the same syntax as before (`"200 per day;50 per hour"`, `"10 per minute"`, `"5/hour"`). `RATELIMIT_STORAGE_URL` accepts `memory://` or a `redis://` URL; when Redis is configured it also backs the GeoIP lookup cache. If Redis is unreachable at boot the service logs a warning and falls back to in-memory limiting rather than refusing to start, and if it becomes unreachable later each request is counted in memory on that replica, so the limits stay in force (per replica) instead of switching off.

---

## 🔌 REST API

For the full detailed documentation including parameter tables and system metrics, visit the `/api-docs` page on your running Redrx instance.

### Authentication
Include your personal API key in request headers. Generate it from the dashboard (this asks for your current password, and an authentication code when two-factor authentication is enabled): only a hash is stored, so the key is shown once, when it is generated. Keys created before this change keep working.
```http
X-API-KEY: your_api_key_here
```

### Shorten a URL
`POST /api/v1/shorten`

<details>
<summary>Request and response</summary>

**Payload:**
```json
{
  "long_url": "https://example.com/my-long-link",
  "custom_code": "my-code",
  "code_length": 6,
  "preview_mode": true,
  "stats_enabled": true,
  "rotate_targets": ["https://alt1.com", "https://alt2.com"],
  "ios_target_url": "https://apps.apple.com/app/id123",
  "android_target_url": "https://play.google.com/store/apps/details?id=com.example",
  "password": "secret-password",
  "expiry_hours": 24,
  "start_at": "2026-06-05T22:00:00Z",
  "end_at": "2026-06-30T23:59:59Z"
}
```

**Response (201 Created):**
```json
{
  "short_code": "my-code",
  "short_url": "https://short.example.com/my-code",
  "long_url": "https://example.com/my-long-link",
  "rotate_targets": ["https://alt1.com", "https://alt2.com"],
  "ios_target_url": "https://apps.apple.com/app/id123",
  "android_target_url": "https://play.google.com/store/apps/details?id=com.example",
  "expires_at": "2026-06-06T22:00:00+00:00",
  "start_at": "2026-06-05T22:00:00+00:00",
  "end_at": "2026-06-30T23:59:59+00:00",
  "password_protected": true,
  "preview_mode": true,
  "stats_enabled": true
}
```
</details>

### Query Link Information
`GET /api/v1/<short_code>`

<details>
<summary>Response</summary>

**Response (200 OK):**
```json
{
  "short_code": "my-code",
  "short_url": "https://short.example.com/my-code",
  "long_url": "https://example.com/my-long-link",
  "rotate_targets": ["https://alt1.com", "https://alt2.com"],
  "ios_target_url": "https://apps.apple.com/app/id123",
  "android_target_url": "https://play.google.com/store/apps/details?id=com.example",
  "preview_mode": true,
  "stats_enabled": true,
  "clicks_count": 42,
  "clicks": 42,
  "created_at": "2026-06-05T22:00:00+00:00",
  "expires_at": "2026-06-06T22:00:00+00:00",
  "start_at": "2026-06-05T22:00:00+00:00",
  "end_at": "2026-06-30T23:59:59+00:00",
  "active": true
}
```
</details>

---

## 🛡️ Security and Hardening

- **SAST and Vulnerability Scanning:** `gosec`, `govulncheck` and CodeQL run on every push and nightly.
- **Supply Chain:** `go.sum` pins a checksum for every dependency; CI runs `go mod verify`, and Trivy and Gitleaks scan the tree.
- **Fail-Closed Blocklist:** If phishing checking is enabled but the blocklist cannot be read and nothing is cached, every destination is rejected rather than silently allowing traffic past an unenforced filter.
- **Session Integrity:** Cookies are HMAC-SHA256 signed, `HttpOnly`, `SameSite=Lax`, and `Secure` outside debug. CSRF tokens are per-session, constant-time compared, and rotated on login.
- **Privacy:** Client IPs are truncated to two octets (IPv4) or two groups (IPv6) before being stored, and `ANONYMIZE_LOGS` masks them in log output.
- **Container:** Runs as a non-root user from a minimal Alpine base. The Go toolchain stays in the build stage, so the runtime image carries only the static binary and its CA certificates — no compiler and no language runtime.
- **Dependabot Enforced:** Automatic dependency tracking for patches and security updates.

---

## 📄 License

This project is licensed under the MIT License. See [LICENSE](LICENSE) for details.
