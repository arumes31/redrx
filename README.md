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
  <b><a href="https://redrx.eu">Live demo: redrx.eu</a></b> · <a href="#-getting-started">Getting started</a> · <a href="#-rest-api">API</a> · <a href="#-configuration">Configuration</a> · <a href="#️-security">Security</a>
</p>

# Redrx

**Redrx** is a self-hosted URL shortener written in Go. It ships as one ~25 MB static binary, stores links in PostgreSQL or SQLite, and uses Redis when you have it. Every redirect is checked against phishing feeds at click time, so a link whose destination turns malicious later stops working on its own.

## 📖 Contents

- [🛠️ Technology Stack](#️-technology-stack)
- [🏗️ Project Architecture](#️-project-architecture)
- [🚀 Getting Started](#-getting-started)
- [📁 Project Structure](#-project-structure)
- [✨ Key Features](#-key-features)
- [🔧 Configuration](#-configuration)
- [🔌 REST API](#-rest-api)
- [🛡️ Security](#️-security)
- [🔁 Development Workflow](#-development-workflow)
- [📏 Coding Standards](#-coding-standards)
- [🧪 Testing](#-testing)
- [🤝 Contributing](#-contributing)
- [📄 License](#-license)

---

## 🛠️ Technology Stack

| Layer | Technology |
|-------|------------|
| Language | Go 1.27.5 (the `go` directive in `go.mod`) |
| HTTP | Standard-library `net/http` routing and `html/template` rendering, no web framework |
| Database | PostgreSQL via `pgx` v5, or SQLite via the pure-Go `modernc.org/sqlite` driver (no cgo) |
| Rate limiting and cache | Redis via `go-redis` v9, with an in-memory fallback |
| Accounts | scrypt password hashes (Werkzeug-compatible), TOTP via `pquerna/otp`, AES-GCM for stored secrets |
| Analytics | MaxMind GeoLite2 (`geoip2-golang`), `mileusna/useragent` |
| QR codes | `skip2/go-qrcode` with `golang.org/x/image` for logo overlays |
| Metrics | Prometheus `client_golang` on `/metrics` |
| Frontend | Bootstrap 5 (dark), Chart.js and Font Awesome, all vendored and embedded in the binary; no CDN |
| Packaging | Multi-stage Docker build on Alpine 3.24, published to GHCR |

---

## 🏗️ Project Architecture

Redrx is one process. `cmd/redrx` loads the configuration, opens the database, and wires the packages under `internal/` into a single `http.Handler`. Requests pass through a fixed middleware chain before they reach a handler:

```mermaid
graph LR
    A[Client] --> B[Panic recovery]
    B --> C[Trusted-proxy headers]
    C --> D[Metrics]
    D --> E[Security headers]
    E --> F[Canonical domain]
    F --> G[Rate limit per IP]
    G --> H[Session + CSRF]
    H --> I[Handler]
    I --> J[(PostgreSQL / SQLite)]
    G --> K[(Redis or memory)]
```

Two background workers run beside the server: one refreshes the phishing blocklist (and, when enabled, removes links that now point at a blocked domain), the other deletes click records past `CLICK_RETENTION_DAYS`.

### How a redirect works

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

## 🚀 Getting Started

### Prerequisites

- Docker with Compose, **or** Go 1.27.5 or newer for a local build
- Optional: a free MaxMind account for country-level analytics

### Docker with the published image (recommended)

1. Copy `example.env` to `.env` and set `SECRET_KEY` (`openssl rand -hex 32`), `POSTGRES_PASSWORD`, `REDIS_PASSWORD` (both URL-safe, e.g. `openssl rand -hex 24`) and `BASE_DOMAIN`. The compose file refuses to start without them.
2. Start the stack. The image is pinned by digest, so you run exactly the build CI verified:
   ```bash
   docker compose -f docker-compose.ghcr.yml up -d
   ```
3. Put a TLS-terminating reverse proxy in front of port 5000 and read [Running behind a reverse proxy](#running-behind-a-reverse-proxy).

### Docker with a local build

```bash
docker compose up --build
```

The application is then at `http://localhost:5000`.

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

### Local development without Docker

The server defaults to SQLite at `db/shortener.db`, so no external services are needed:

```bash
# Linux / macOS
SECRET_KEY=dev-secret REDRX_DEBUG=true BASE_DOMAIN=localhost:5000 go run ./cmd/redrx
```

```powershell
# Windows PowerShell
$env:SECRET_KEY = "dev-secret"; $env:REDRX_DEBUG = "true"; $env:BASE_DOMAIN = "localhost:5000"
go run ./cmd/redrx
```

`REDRX_DEBUG` (or the legacy `FLASK_DEBUG`) relaxes the canonical-domain redirect, allows a fallback `SECRET_KEY`, and drops the `Secure` flag from cookies so plain HTTP works locally. Never set it in production.

---

## 📁 Project Structure

```
cmd/redrx/            Entrypoint, logging, background blocklist refresh and click retention
internal/config/      Environment configuration and trusted-proxy resolution
internal/store/       Database access and additive migrations; schema matches the previous SQLAlchemy models
internal/security/    Werkzeug-compatible password hashing, TOTP secret encryption, recovery codes
internal/session/     Signed cookie sessions and CSRF tokens
internal/ratelimit/   Flask-Limiter-compatible limit parsing, memory and Redis backends
internal/safety/      Blocked-domain and phishing-feed enforcement
internal/pow/         Proof-of-work challenges for anonymous link creation
internal/geo/         MaxMind lookups and IP anonymisation
internal/qr/          QR rendering with colours and logo overlay
internal/shortcode/   Short code generation and validation
internal/web/         HTTP handlers, middleware, templates and static assets (embedded)
.github/workflows/    CI: tests, lint, SAST, dependency and image scanning, publishing
```

---

## ✨ Key Features

- 🔗 **Custom short codes:** choose your own or get a random one. Names of the app's own routes are reserved.
- 🔄 **Rotating and device-specific targets:** split traffic over several destinations, or send iOS and Android to different URLs.
- 🔒 **Password-protected links:** scrypt-hashed, with per-IP and per-link attempt limits.
- 📅 **Scheduling and expiry:** `start_at` / `end_at` windows and a time-to-live; drafts stay offline until published.
- 🎨 **QR codes:** PNG codes in your colours, optionally with a logo in the centre.
- 📊 **Analytics:** clicks over time, countries, browsers, platforms and referring sites, with truncated IPs, Do-Not-Track support and an optional consent banner.
- 🚨 **Phishing protection:** destinations are checked against blocklists at creation and at every click, with optional automatic removal.
- 👤 **Accounts:** TOTP two-factor authentication with recovery codes, password change, log-out-everywhere, hashed API keys, and self-service account deletion.
- ⚙️ **Access controls:** turn off public registration or anonymous link creation; anonymous creation is gated by proof-of-work.
- 📦 **Single binary:** templates and assets are embedded, so there is no runtime, interpreter or asset directory to ship.

---

## 🔧 Configuration

All settings are environment variables. `example.env` lists them with comments.

| Category | Variable | Default | Description |
|----------|----------|---------|-------------|
| **Core** | `SECRET_KEY` | - | Strong cryptographic key for session signing and hashing. Enforced in production; documented placeholder values are refused, and keys under 32 characters log a warning. Rotating it logs everyone out and invalidates stored TOTP secrets and recovery codes. |
| **Core** | `ALLOW_WEAK_SECRET_KEY` | `false` | Escape hatch that lets an existing deployment boot with a placeholder `SECRET_KEY` while it plans a rotation. |
| **Domain & URLs** | `BASE_DOMAIN` | `short.example.com` | Base host string used when formatting shortened URLs. |
| **Domain & URLs** | `SHORT_CODE_LENGTH` | `6` | Default length of generated short codes (uppercase letters and digits). |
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
| **Limits** | `RATELIMIT_LINK_PASSWORD` | `1000 per hour` | Per-link budget for password attempts on a protected link, counted over all addresses, in addition to the per-IP `RATELIMIT_AUTH`. Keep it above what one address can send under `RATELIMIT_AUTH` (600 an hour by default), or a single client can lock a link for everyone. |
| **Limits** | `RATELIMIT_REGISTER` | `5 per hour` | Rate limit for new user registrations. |
| **Access** | `DISABLE_ANONYMOUS_CREATE` | `false` | When true, only authenticated users can shorten links. |
| **Access** | `DISABLE_REGISTRATION` | `false` | When true, public registration routes are disabled. |
| **Abuse prevention** | `ANONYMOUS_POW_DIFFICULTY` | `16` | Proof-of-work difficulty for anonymous link creation; `0` disables it, maximum `28`. |
| **Privacy & SEO** | `ENABLE_CONSENT_BANNER` | `false` | Ask visitors for consent before recording anonymous click analytics. |
| **Privacy & SEO** | `HONOR_DO_NOT_TRACK` | `true` | Skip click analytics whenever the browser sends `DNT: 1`. |
| **Privacy & SEO** | `CLICK_RETENTION_DAYS` | `0` | Delete click analytics older than this many days (checked at boot and daily). `0` keeps them until their link is deleted. |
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

The full reference, with parameter tables, is served at `/api-docs` on a running instance.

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

## 🛡️ Security

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

**What the application enforces**

- **Sessions:** new accounts start from a random session epoch, so a cookie from a deleted account never fits a later one. HMAC-SHA256 signed cookies, `HttpOnly`, `SameSite=Lax`, `Secure` outside debug, 30-day lifetime. Logout revokes the session id server-side; changing the password or the 2FA state signs out every other session.
- **CSRF:** a per-session token is required on every state-changing request and rotated on login. The JSON API is authenticated by the `X-API-KEY` header only, never by cookie.
- **Passwords:** scrypt (N=32768, r=8, p=1), at least 8 characters, constant-time comparison, and a dummy hash for unknown users so login timing does not reveal which accounts exist. Legacy hashes are upgraded on login.
- **Sensitive changes need the password again** (and a 2FA code when enabled): API-key regeneration, 2FA setup and removal, password change, account deletion.
- **Rate limits:** per IP on every route except logout, `/health`, `/metrics`, `robots.txt` and `sitemap.xml`, plus per account on login, TOTP and re-authentication, and per link on link passwords. Keys built from user input are hashed, so oversized input cannot grow the counter store.
- **Input handling:** destinations must be absolute `http(s)` URLs of at most 4096 bytes without embedded credentials; request bodies are capped at 1 MB; uploaded logos are size-checked before decoding; SQL is parameterised throughout; templates are auto-escaped; CSV exports neutralise spreadsheet formulas.
- **HTTP headers:** a Content-Security-Policy limited to the instance's own origin (`form-action`, `frame-ancestors`, `base-uri` and `object-src` included), HSTS, `X-Frame-Options`, `X-Content-Type-Options`, `Referrer-Policy`, `Permissions-Policy` and `Cross-Origin-Opener-Policy`. Pages rendered for a signed-in user are sent `no-store`.
- **Privacy:** client IPs are truncated to two octets (IPv4) or two groups (IPv6) before storage, new clicks keep only the host of a referrer (rows written by older versions keep what they stored until deleted), `DNT: 1` is honoured, `CLICK_RETENTION_DAYS` bounds how long clicks are kept, and `ANONYMIZE_LOGS` masks addresses in logs. Users can delete their account with all links and click records.
- **Audit log:** logins and failures, logout-everywhere, API-key regeneration, 2FA and password changes and account deletions are logged as `audit` events with the user id and client address.
- **Fail-closed blocklist:** if phishing checking is enabled but the list cannot be read and nothing is cached, every destination is rejected.
- **Secrets:** `SECRET_KEY` is required in production and published placeholder values are refused. API keys and recovery codes are stored only as digests; TOTP secrets are encrypted with AES-GCM.

**What the pipeline enforces**

- On every pull request: tests with the race detector, `golangci-lint`, `gosec`, `govulncheck`, CodeQL, Trivy, Gitleaks, a licence check, dependency review and an image scan.
- Nightly: `govulncheck` and `gosec`, licence drift, and a scan of the published image. CodeQL also runs on a schedule.
- `go.sum` pins a checksum for every dependency and CI runs `go mod verify`; actions and base images are pinned by digest; Dependabot opens daily update PRs.
- The image runs as a non-root user (UID 10001); the compose files add a read-only root filesystem, drop all capabilities and set `no-new-privileges`. `:latest` is only published after the tests pass and the image scan finds no fixable HIGH or CRITICAL vulnerability.

**Known limits**

- `script-src` still allows `'unsafe-inline'`, because the templates carry inline scripts.
- There is no e-mail delivery, so there is no password reset and no e-mail verification: registration reveals whether a username or e-mail is taken.
- The compose files publish port 5000 on all interfaces. Bind it to the proxy's network or firewall it, so clients cannot bypass TLS.

---

## 🔁 Development Workflow

1. Branch from `main`; direct commits to `main` are not accepted. `@arumes31` owns every path (`.github/CODEOWNERS`).
2. Make the change with its tests, then run the checks from [Testing](#-testing) and `golangci-lint run ./...` locally.
3. Open a pull request. **Security Analysis** (build, tests with the race detector, lint, gosec, govulncheck, dependency, licence, secret and image scans) and **CodeQL** must be green. Automated reviewers comment on pull requests from branches of this repository.
4. Merging to `main` runs **Build and Publish Image**: tests, a Trivy gate, then a push to `ghcr.io/arumes31/redrx`.

Commit subjects follow Conventional Commits (`fix:`, `feat:`, `docs:`, `chore(deps):`).

---

## 📏 Coding Standards

- `gofmt` formatting and the linters in [`.golangci.yml`](.golangci.yml) (`staticcheck`, `errcheck`, `revive`, `gocritic`, `errorlint`, `noctx`, `sqlclosecheck` and others) with no new findings.
- Standard library first: a dependency needs a reason a few lines of code cannot meet. JS, CSS and fonts are vendored under `internal/web/static`, never loaded from a CDN.
- SQL goes through `internal/store` with `?` placeholders; nothing user-supplied is concatenated into a query.
- Every state-changing route is registered through `s.limit(...)` so it gets rate limiting, the session and the CSRF check. Routes for signed-in users also go through `requireLogin`, and anything that touches a link checks ownership with `ownedLink`.
- Comments explain why, not what. A `#nosec` or `//nolint` needs its reason on the same line.
- Errors are logged server-side and never returned to the client verbatim.

---

## 🧪 Testing

```bash
go test ./...              # full suite
go test -race ./...        # with the race detector, as CI runs it
go vet ./...               # static analysis
golangci-lint run ./...    # linters (CI uses v2.14.0)
```

Without a local Go toolchain, run the same commands in the build image:

```bash
docker run --rm -v "$PWD:/src" -w /src golang:1.27.5 go test ./...
```

Tests are standard `testing` table and scenario tests next to the code they cover. The web tests drive the real handler stack through `httptest` against a copy of `internal/store/testdata/legacy_python.db`, a SQLite file written by the previous Python application, which proves that existing databases, password hashes and timestamp formats stay compatible. Security behaviour has its own files: `account_security_test.go`, `audit_fixes_test.go` and `hardening_test.go` in `internal/web`.

---

## 🤝 Contributing

Issues and pull requests are welcome. Please:

- follow the [Development Workflow](#-development-workflow) and [Coding Standards](#-coding-standards) above;
- add a test for any behaviour change. `internal/web/hardening_test.go` is a good model for a handler test, and `internal/web/handlers_security.go` for a handler that re-authenticates before a sensitive change;
- update this README and `example.env` when you add or change a setting;
- report security problems privately, as [SECURITY.md](SECURITY.md) describes, not in a public issue.

---

## 📄 License

MIT. See [LICENSE](LICENSE).
