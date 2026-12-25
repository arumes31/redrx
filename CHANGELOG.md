# Changelog

All notable changes to Redrx are recorded here. The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and releases will follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

There is no tagged release yet. This list covers the main changes since the rewrite in Go in July 2026.

## [Unreleased]

### Added

- Container images for `linux/arm64`, an `edge` tag for builds of `main`, version tags for releases, and build-provenance attestations.
- Password change, account deletion and "Log out everywhere" in the security settings (#280, #316).
- `CLICK_RETENTION_DAYS` deletes old click records (#316).
- `RATELIMIT_LOGIN_ACCOUNT` limits login attempts per account (#280), and `RATELIMIT_LINK_PASSWORD` limits password attempts per link (#316).
- `EXPIRED_LINK_RETENTION_DAYS` deletes links created without an account 30 days after they expired. Set it to `0` before the upgrade to keep them; older Compose files do not take it from `.env`.
- `METRICS_TOKEN` protects `/metrics` with a bearer token (#280).
- Audit log records for logins and account changes (#316).

### Changed

- API keys are stored as hashes and shown once. Existing keys keep working (#280).
- New API keys and changes to two-factor login need the current password (#298).
- The Compose files start Redis with a password, so `REDIS_PASSWORD` is now required (#280).
- `/metrics` answers `403` unless `METRICS_TOKEN` or `METRICS_PUBLIC=true` is set (#298).
- Published placeholder values for `SECRET_KEY` are refused. `ALLOW_WEAK_SECRET_KEY=true` allows them during a migration (#280).
- Session cookies now carry a revocable id. Older cookies are rejected, so everyone logs in once more after the upgrade (#289).
- Analytics keep only the host name of a referrer (#316).
- The Compose files connect the application as the ordinary role `redrx_app` instead of the PostgreSQL superuser. The new service `db-role` creates it and hands over existing tables. `POSTGRES_APP_PASSWORD` can give it its own password. If your database password is percent-encoded in `.env`, change it to letters and digits before you take over the new file.
- `RATELIMIT_LOGIN_ACCOUNT` counts login attempts per client. All clients together get ten times as many, so attempts from one address no longer lock an account.
- The codes of deleted links stay reserved for their previous owner.
- Per-IP rate limits count an IPv6 `/64` network as one client.
- QR logos may have at most 4096 pixels a side.

### Fixed

- The default phishing feed uses the current phish.co.za download. The old address returned 404, so the list was never refreshed (#327).
- `docker-compose.ghcr.yml` no longer pins an image digest that was removed from the registry.
- The Compose files pass every documented application setting from `.env` to the container, including `TRUSTED_PROXIES` and `DISABLE_REGISTRATION`.
- Rate limits stay in force in memory when Redis fails at runtime (#280).
- The client address is read from every `X-Forwarded-For` line a trusted proxy sends, not only the first.
- Links that are being clicked can be deleted on PostgreSQL. Before, a click at the wrong moment made the delete fail.
- The blocklist refreshes at every `PHISHING_CHECK_INTERVAL`. Before, every second refresh was skipped.
- The link export and the phishing sweep read links in batches instead of loading all of them into memory. An export that fails half way breaks off instead of looking complete.
- SQLite keeps enforcing foreign keys and waiting for locks after a dropped connection.
- A blocklist entry without a dot, such as a stray `com`, no longer blocks every link below it.

### Security

- Images for both architectures are scanned before anything is published. The publishing build reuses the cached layers of the scanned build; CI does not compare the two results.
- The PostgreSQL driver (pgx 5.14.0) fixes three published vulnerabilities. A `DATABASE_URL` with `sslmode=verify-ca` and no root certificate now checks the host name as well, and PostgreSQL 14 is no longer supported.
- More published example values for `SECRET_KEY` are refused, among them the text `$(openssl rand -hex 32)`.
- Two-factor setup can only be finished in the session that started it, within ten minutes.
- Password hashing runs at most four times in parallel, which bounds its memory use.
- Startup errors no longer repeat the database or Redis URL, which can hold a password.
- Logging out revokes the session on the server, so a copied cookie stops working (#289).
- Only canonical local paths are accepted as redirect targets after login (#289).
- Access to a password-protected link ends when its password changes or its code is reused (#289).
- Host names are compared with the blocklist in the form a browser uses (#289).
- Destinations that spell an IPv4 address unusually, such as `http://16909060/`, are refused.
- With `USE_CLOUDFLARE=true`, `CF-Connecting-IP` is ignored when the proxy chain shows a visitor with a public address who did not come through Cloudflare.

[Unreleased]: https://github.com/arumes31/redrx/commits/main
