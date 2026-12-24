<p align="center">
  <picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/banner-dark.svg">
  <img src=".github/assets/banner-light.svg" alt="Redrx — Short links with security checks and analytics" width="100%">
</picture>
</p>

<p align="center">
  <a href="https://github.com/arumes31/redrx/actions/workflows/docker-build.yml"><img src="https://img.shields.io/github/actions/workflow/status/arumes31/redrx/docker-build.yml?branch=main&style=flat-square&logo=github&label=build" alt="Build status"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/arumes31/redrx?style=flat-square&logo=go" alt="Go version">
  <img src="https://img.shields.io/badge/security-gosec%20%7C%20govulncheck%20%7C%20CodeQL-yellow?style=flat-square" alt="Security scanning">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/arumes31/redrx?style=flat-square" alt="License"></a>
</p>

<p align="center">
  <b><a href="https://redrx.eu">Live demo: redrx.eu</a></b> · <a href="#-getting-started">Getting started</a> · <a href="docs/reference.md#-rest-api">API</a> · <a href="docs/reference.md#-configuration">Configuration</a> · <a href="docs/reference.md#️-security">Security</a>
</p>

# Redrx

**Redrx** is a self-hosted URL shortener written in Go. It ships as one ~25 MB static binary, stores links in PostgreSQL or SQLite, and uses Redis when you have it. Every redirect is checked against phishing feeds at click time, so a link whose destination turns malicious later stops working on its own.

<details>
<summary>Contents</summary>

[Getting started](#-getting-started) · [Features](#-key-features) · [Configuration and API](docs/reference.md) · [Contributing](#-contributing) · [License](#-license)

</details>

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
3. Put a TLS-terminating reverse proxy in front of port 5000 and read [Running behind a reverse proxy](docs/reference.md#running-behind-a-reverse-proxy).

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

<a name="-technology-stack"></a>
<a name="-project-architecture"></a>
<a name="how-a-redirect-works"></a>
<a name="-project-structure"></a>
<a name="-configuration"></a>
<a name="running-behind-a-reverse-proxy"></a>
<a name="-rest-api"></a>
<a name="authentication"></a>
<a name="shorten-a-url"></a>
<a name="query-link-information"></a>
<a name="-security"></a>
<a name="-development-workflow"></a>
<a name="-coding-standards"></a>
<a name="-testing"></a>

## Documentation

See the [reference guide](docs/reference.md) for architecture, configuration,
reverse-proxy setup, API examples, security and development tests.

## 🤝 Contributing

Issues and pull requests are welcome. Please:

- follow the [Development Workflow](docs/reference.md#-development-workflow) and [Coding Standards](docs/reference.md#-coding-standards);
- add a test for any behaviour change. `internal/web/hardening_test.go` is a good model for a handler test, and `internal/web/handlers_security.go` for a handler that re-authenticates before a sensitive change;
- update this README and `example.env` when you add or change a setting;
- report security problems privately, as [SECURITY.md](SECURITY.md) describes, not in a public issue.

---

## 📄 License

MIT. See [LICENSE](LICENSE).
