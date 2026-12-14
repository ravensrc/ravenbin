# Changelog

All notable changes to Ravenbin are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.1.0] - 2026-12-15

### Added

- Set `RAW_ONLY=true` to disable the web UI and serve plain text at paste
  links. The root returns an empty 302 redirect to `https://ravensrc.net`.
  In this mode a link preview can consume a burn paste. HEAD requests never do.
- Set `MAX_STORAGE_BYTES` to limit compressed paste storage. The default is
  unlimited. Uploads that exceed the configured budget return 507.
- Added `MAX_CONCURRENT` for simultaneous transfers and `RATE_LIMIT_CLIENTS`
  for individual rate-limit buckets. The defaults are 32 and 65,536.

### Changed

- Pre-rendered the upload form and added gzip compression for the form and
  static assets. Improved keyboard navigation, mobile controls and copy feedback.
- The log viewer displays 10,000 lines per page and searches the first
  million lines. Copy and download still include the full paste.
- Updated `klauspost/compress` to v1.21.0. Existing RVN1/S2 files, paste URLs
  and delete tokens remain valid.

### Fixed

- Restored pastes with mixed-case directory prefixes after restarts on
  case-insensitive filesystems.
- Prevented concurrent identical uploads from creating duplicate pastes
  when deduplication is enabled and their lifetimes match.
- Verified decoded paste contents against their stored checksum and rejected
  invalid file sizes before allocating read buffers.

### Security

- Raw reads now require private cache revalidation to respect expiry and
  deletion. Purge old CDN entries on upgrade.
- Rejected malformed queries and ambiguous upload options that could silently
  disable burn-after-read.
- Prevented key collisions from overwriting existing files. Unix storage
  volumes now need hard-link support.

## [1.0.0] - 2026-12-13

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

[Unreleased]: https://github.com/RavenSRC/ravenbin/compare/v1.1.0...develop
[1.1.0]: https://github.com/RavenSRC/ravenbin/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/RavenSRC/ravenbin/releases/tag/v1.0.0
