# Changelog

All notable changes to Ravenbin are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.0.0] 2026-12-13

### Added

- Pastebin HTTP API: upload with `POST /documents`, read with `GET /raw/{key}`,
  delete with a per-paste delete token.
- Built-in web UI with a log viewer: severity highlighting, line filtering,
  stack-trace grouping and shareable line links (`#L10-L20`).
- Per-paste lifetimes (`ttl`) and burn-after-read pastes.
- Embedded storage engine: S2-compressed files, in-memory LRU cache, atomic
  writes and background expiry. No database or external service required.
- Per-IP rate limiting (IPv6 clients are grouped by /64) with proxy-aware
  client address detection (`TRUSTED_PROXIES`).
- Optional write tokens to restrict who may upload (`WRITE_TOKENS`).
- `-version` flag, and the version is logged at startup.
- Release binaries for Linux, macOS and Windows (amd64 and arm64), and a
  multi-architecture container image at `ghcr.io/ravensrc/ravenbin`.
- Community files: contributing guide, code of conduct, security policy,
  issue and pull request templates, and GitHub Actions workflows for CI,
  CodeQL, `govulncheck` and releases.

### Security

- The Content-Security-Policy now also sets `base-uri 'none'` and
  `form-action 'none'`, which do not fall back to `default-src`.
- Container images and release binaries are built with a supported Go
  toolchain.
