<div align="center"><a name="redrx"></a>

<p><picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/banner-dark.svg">
  <img src=".github/assets/banner-light.svg" alt="Redrx: short links, checked at every click" width="100%">
</picture></p>

**A self-hosted URL shortener with phishing checks, analytics and QR codes.**

[Live demo](https://redrx.eu) · [Docs](docs/reference.md) · [API](docs/reference.md#-rest-api) · [Changelog](CHANGELOG.md) · [Issues](https://github.com/arumes31/redrx/issues)

[![Go version][badge-go]](go.mod)
[![CI status][badge-ci]][ci]
[![License: MIT][badge-license]](LICENSE)
[![Container image on GHCR][badge-ghcr]][ghcr]
[![GitHub stars][badge-stars]](#star-history)

</div>

Redrx is one static Go binary of about 25 MB. It stores links in PostgreSQL or SQLite and uses Redis when you have it. If a destination turns up on a phishing blocklist after the link was created, the link stops working on its own.

<details>
<summary>Table of contents</summary>

[Features](#features) · [How it works](#how-it-works) · [Quick start](#quick-start) · [Installation](#installation) · [Configuration](#configuration) · [Documentation](#documentation) · [Contributing](#contributing) · [Community and support](#community-and-support) · [Star history](#star-history) · [License](#license)

</details><a name="-key-features"></a>

## Features

<p><picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/features-dark.svg">
  <img src=".github/assets/features-light.svg" alt="Six features: link safety on every click, analytics with truncated IPs, QR codes with colours and logo, routing by device or rotation, password and expiry controls, one binary on Postgres or SQLite" width="100%">
</picture></p>

- **Phishing protection:** Redrx checks destinations against blocklists when a link is created and at every click.
- **Analytics with limits:** see countries, browsers, platforms and referring sites. IPs are truncated and Do Not Track is honoured.
- **Flexible targets:** rotate between destinations, or send iOS and Android to their own URLs.
- **Link controls:** set a custom code, a password, a start and end time, or an expiry. Drafts stay offline until you publish them.
- **QR codes:** download PNG codes in your colours, with your logo in the centre.
- **Accounts:** two-factor login with recovery codes, hashed API keys and self-service account deletion.
- **Abuse protection:** rate limits per visitor, and proof of work for anonymous links. You can also turn off anonymous links and sign-ups.

## How it works

<p><picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/how-it-works-dark.svg">
  <img src=".github/assets/how-it-works-light.svg" alt="Three steps: shorten a URL, check it at every click, count the click and go" width="100%">
</picture></p>

You shorten a URL in the browser or through the API. At every click, Redrx checks the link's schedule, its password and the blocklist. It then counts the click and shows the destination for five seconds before it opens.<a name="-getting-started"></a>

## Quick start

Try Redrx on your own machine with Docker and SQLite. Run this in a Linux, macOS or WSL shell:

```bash
docker run -d --name redrx \
  -p 127.0.0.1:5000:5000 \
  -e BASE_DOMAIN=localhost:5000 \
  -e SECRET_KEY="$(openssl rand -hex 32)" \
  -v redrx_db:/app/db \
  -v redrx_data:/app/data \
  ghcr.io/arumes31/redrx:latest
```

Open <http://localhost:5000> and shorten a URL. Three things differ from a real deployment:

- Redrx always prints short links with `https://`. Here, change that to `http://` before you open one.
- Use `localhost`, not an IP address. Any other host name redirects to `https://` plus `BASE_DOMAIN`.
- Links are refused until the first blocklist download finishes. Follow it with `docker logs -f redrx`.

To remove the trial and its data, run `docker rm -f redrx && docker volume rm redrx_db redrx_data`.<a name="prerequisites"></a><a name="docker-with-the-published-image-recommended"></a><a name="docker-with-a-local-build"></a><a name="local-development-without-docker"></a>

## Installation

<details open>
<summary><b>Docker (GHCR)</b></summary>

### PostgreSQL and Redis

Use the published [Compose file](docker-compose.ghcr.yml) for a public instance. Its comments explain each choice.

```bash
mkdir -p redrx && cd redrx
curl -fsSLo docker-compose.yml \
  https://raw.githubusercontent.com/arumes31/redrx/main/docker-compose.ghcr.yml
[ -e .env ] || cat > .env <<END
BASE_DOMAIN=short.example.com
SECRET_KEY=$(openssl rand -hex 32)
POSTGRES_PASSWORD=$(openssl rand -hex 24)
POSTGRES_APP_PASSWORD=$(openssl rand -hex 24)
REDIS_PASSWORD=$(openssl rand -hex 24)
END
chmod 600 .env
```

1. In `.env`, set `BASE_DOMAIN` to your public host name, without `https://`. Redrx refuses to start with the example value.
2. Start it with `docker compose up -d app`. PostgreSQL and Redis start with it.
3. Put a reverse proxy with TLS in front of port 5000 and block direct access to that port.
4. Set `TRUSTED_PROXIES` as [Running behind a reverse proxy](docs/reference.md#running-behind-a-reverse-proxy) explains. Without it, all visitors share one rate limit.

For country statistics, add `MAXMIND_ACCOUNT_ID` and `MAXMIND_LICENSE_KEY` from a free MaxMind account to `.env`, then run `docker compose up -d`.

### One container with SQLite

For a small instance, save this as `docker-compose.yml`. It needs only `BASE_DOMAIN` and `SECRET_KEY` in `.env`. Paste the output of `openssl rand -hex 32` as the key, because `.env` does not run commands:

```yaml
services:
  app:
    image: ghcr.io/arumes31/redrx:latest
    ports:
      # reachable from this host only
      - "127.0.0.1:5000:5000"
    environment:
      # keep it: a new key breaks 2FA
      - SECRET_KEY=${SECRET_KEY:?set it in .env}
      # public host, without https://
      - BASE_DOMAIN=${BASE_DOMAIN:?set it in .env}
      # IP of your reverse proxy
      - TRUSTED_PROXIES=${TRUSTED_PROXIES:-}
    volumes:
      - redrx_db:/app/db # SQLite database
      - redrx_data:/app/data # blocklist
    restart: unless-stopped
volumes:
  redrx_db:
  redrx_data:
```

Then run `docker compose up -d`. The [Quick start](#quick-start) command is the same setup with `docker run`.

Named volumes get the right owner on first use. A bind mount must belong to UID and GID `10001` before the first start: `sudo install -d -o 10001 -g 10001 -m 0750 /srv/redrx/db /srv/redrx/data`. See [Storage and upgrades](docs/reference.md#storage-backups-and-upgrades) for existing directories.

### Tags

Images are built for `linux/amd64` and `linux/arm64`.

| Tag | Points to |
|---|---|
| `latest` | The most recent build, from `main` or a release. |
| `X.Y.Z`, `X.Y` | A release. These tags appear with the first release. |
| `edge` | The most recent build of `main`. |
| `sha-<full commit>` | One exact build of `main`. Pin it for reproducible deployments. |

### Update

[Back up the database](docs/reference.md#storage-backups-and-upgrades) and `.env` first. To keep anonymous links that expired long ago, set `EXPIRED_LINK_RETENTION_DAYS=0` in the Compose file; files from before December 25, 2026 do not take it from `.env`. Then run `docker compose pull && docker compose up -d app`.

<details>
<summary><b>Troubleshooting</b></summary>

Start with the logs: `docker compose logs -f app`, or `docker logs -f redrx` for the quick start.

- **`denied` on pull:** the image is public, so an old login is in the way. Run `docker logout ghcr.io` and pull again.
- **`no matching manifest for linux/arm64`** (Apple Silicon, Raspberry Pi): that image predates the arm64 builds. Pull `latest` again. On a Mac you can also emulate it with `DOCKER_DEFAULT_PLATFORM=linux/amd64`.
- **`unable to open database file` or `permission denied`:** the mounted directory is not writable for UID `10001`.
- **Every new link is refused:** the blocklist could not be downloaded. Allow outbound HTTPS to `phish.co.za`, or set `PHISHING_LIST_URLS`.
- **A setting has no effect:** run `docker compose up -d app` after you change `.env`. In your own Compose file, also list the variable under `environment:`.

</details>

</details>

<details>
<summary><b>Docker (local build)</b></summary>

Clone the repository and create `.env` as above, with `BASE_DOMAIN=localhost:5000` for local use. Then run `docker compose up -d --build web`.

</details>

<details>
<summary><b>Go without Docker</b></summary>

You need Go 1.27.5 or newer. Redrx uses SQLite at `db/shortener.db` by default, so it needs no other service.

```bash
git clone https://github.com/arumes31/redrx.git
cd redrx && mkdir db
SECRET_KEY=dev-secret REDRX_DEBUG=true \
  BASE_DOMAIN=localhost:5000 go run ./cmd/redrx
```

In PowerShell, set each variable first, for example `$env:SECRET_KEY = "dev-secret"`.

`REDRX_DEBUG` turns off the domain redirect and the `Secure` cookie flag so that plain HTTP works. Never set it on a public instance.

</details><a name="-configuration"></a>

## Configuration

Redrx reads environment variables only. These are the ones most people change:

| Variable | Default | Required | Description |
|---|---|---|---|
| `SECRET_KEY` | none | Yes | Signs sessions, protects 2FA secrets |
| `BASE_DOMAIN` | none | Yes | Public host name, without `https://` |
| `TRUSTED_PROXIES` | none | Behind a proxy | Proxy IPs whose headers are trusted |
| `USE_CLOUDFLARE` | `false` | With Cloudflare | Takes visitor IPs from Cloudflare |
| `DATABASE_URL` | SQLite | No | `postgresql://` or `sqlite:///` URL |
| `RATELIMIT_STORAGE_URL` | `memory://` | No | A `redis://` URL shares limits |
| `EXPIRY_HOURS` | `24` | No | Default lifetime of a new link |
| `DISABLE_REGISTRATION` | `false` | No | Closes sign-up |
| `DISABLE_ANONYMOUS_CREATE` | `false` | No | Only signed-in users create links |
| `CLICK_RETENTION_DAYS` | `0` | No | Deletes older clicks, `0` keeps all |
| `EXPIRED_LINK_RETENTION_DAYS` | `30` | No | Deletes expired anonymous links after this many days, `0` keeps them |

The [full table](docs/reference.md#-configuration) lists every setting, and [`example.env`](example.env) has a commented template.<a name="-technology-stack"></a><a name="-project-architecture"></a><a name="how-a-redirect-works"></a><a name="-project-structure"></a><a name="running-behind-a-reverse-proxy"></a><a name="-rest-api"></a><a name="authentication"></a><a name="shorten-a-url"></a><a name="query-link-information"></a><a name="-security"></a>

## Documentation

- [Architecture](docs/reference.md#️-project-architecture) and [how a redirect works](docs/reference.md#how-a-redirect-works)
- [Configuration](docs/reference.md#-configuration) and [reverse proxy setup](docs/reference.md#running-behind-a-reverse-proxy)
- [Storage, backups and upgrades](docs/reference.md#storage-backups-and-upgrades)
- [REST API](docs/reference.md#-rest-api), also served at `/api-docs` on every instance
- [Security design](docs/reference.md#️-security)<a name="-contributing"></a><a name="-development-workflow"></a><a name="-coding-standards"></a><a name="-testing"></a>

## Contributing

Issues and pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first, or pick a [good first issue](https://github.com/arumes31/redrx/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22).

<a href="https://github.com/arumes31/redrx/graphs/contributors"><img src="https://contrib.rocks/image?repo=arumes31/redrx" alt="Redrx contributors"></a>

## Community and support

- Ask a question or report a bug in [Issues](https://github.com/arumes31/redrx/issues/new/choose).
- Report a vulnerability privately, as [SECURITY.md](SECURITY.md) describes.
- Everyone here follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Star history

<a href="https://www.star-history.com/#arumes31/redrx&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=arumes31/redrx&type=Date&theme=dark">
    <img src="https://api.star-history.com/svg?repos=arumes31/redrx&type=Date" alt="Star history of arumes31/redrx" width="100%">
  </picture>
</a><a name="-license"></a>

## License

Redrx is released under the [MIT License](LICENSE).

[badge-go]: https://img.shields.io/github/go-mod/go-version/arumes31/redrx?style=flat-square&labelColor=black&logo=go&logoColor=white
[badge-ci]: https://img.shields.io/github/actions/workflow/status/arumes31/redrx/security-analysis.yml?branch=main&style=flat-square&labelColor=black&logo=githubactions&logoColor=white&label=CI
[badge-license]: https://img.shields.io/github/license/arumes31/redrx?style=flat-square&labelColor=black
[badge-ghcr]: https://img.shields.io/badge/ghcr.io-arumes31%2Fredrx-2496ED?style=flat-square&labelColor=black&logo=docker&logoColor=white
[badge-stars]: https://img.shields.io/github/stars/arumes31/redrx?style=flat-square&labelColor=black&logo=github
[ci]: https://github.com/arumes31/redrx/actions/workflows/security-analysis.yml?query=branch%3Amain
[ghcr]: https://github.com/arumes31/redrx/pkgs/container/redrx
