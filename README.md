# RavenSRC Ravenbin

[![CI](https://github.com/ravensrc/ravenbin/actions/workflows/ci.yml/badge.svg)](https://github.com/ravensrc/ravenbin/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/ravensrc/ravenbin)](https://github.com/ravensrc/ravenbin/releases)
[![Go Report Card](https://goreportcard.com/badge/github.com/ravensrc/ravenbin)](https://goreportcard.com/report/github.com/ravensrc/ravenbin)
[![License: MIT](https://img.shields.io/github/license/ravensrc/ravenbin)](LICENSE)

RavenSRC Ravenbin is RavenSRC's pastebin and diagnostic log server, built for the rapidly changing gaming industry and designed to be highly performant and secure. Ravenbin provides an HTTP API allowing you to pipe logs straight from your terminal, read them back as plain text or in the browser, and control how long they stay available, including burn-after-read pastes.

In addition, Ravenbin ships as a single binary with the web UI and log viewer built in, allowing your system to remain free of databases and other external services.

## Features

- Upload from the terminal with `curl`, or from the built-in web form.
- Log viewer with severity highlighting, line filtering, stack-trace grouping and shareable line links such as `#L10-L20`.
- Per-paste lifetimes and burn-after-read pastes.
- Compressed on-disk storage with an in-memory cache. Pastes survive restarts.
- Per-IP rate limiting, optional write tokens for uploads, and a delete token for every paste.
- Strict security headers and a Content-Security-Policy on every response.

## Documentation

### Installation

**Release binary.** Download the archive for your platform from the [releases page](https://github.com/ravensrc/ravenbin/releases) (Linux, macOS and Windows; amd64 and arm64), then run `ravenbin`.

**Docker.**

```sh
docker run -d --name ravenbin -p 8080:8080 -v ravenbin-data:/data ghcr.io/ravensrc/ravenbin:latest
```

The container runs as user `65532`. If you bind-mount a host directory instead of a named volume, make it writable by that user.

**Go.**

```sh
go install github.com/ravensrc/ravenbin/cmd/ravenbin@latest
```

### Quick start

Requires Go 1.26 or newer.

```sh
CGO_ENABLED=0 go build ./cmd/ravenbin
./ravenbin
```

Then open `http://localhost:8080`. To run it in Docker instead, use `docker compose up -d --build`. Run `ravenbin -version` to print the version.

### Usage

```sh
# Upload a log
tail -n 200 app.log | curl -s -X POST --data-binary @- https://host/documents

# Upload with a 24 hour lifetime, deleted after the first read
curl -s --data-binary @app.log 'https://host/documents?ttl=24h&burn=true'

# Read and delete
curl -s https://host/raw/<key>
curl -s -X DELETE -H "Authorization: Bearer <delete_token>" https://host/documents/<key>
```

An upload returns JSON:

```json
{
  "key": "LVJ6M9LOgxi0",
  "url": "https://host/LVJ6M9LOgxi0",
  "delete_token": "…",
  "expires_at": "2026-12-20T13:21:58Z"
}
```

Keep the `delete_token`: it is shown only once. If the same text was already stored, you get the existing paste back with `"deduplicated": true` and an empty `delete_token`; only the first uploader can delete it.

| Route | Purpose |
|---|---|
| `POST /documents` | Upload the raw request body |
| `GET /raw/{key}` | Plain text |
| `GET /{key}` | Log viewer |
| `GET /` | Web form |
| `DELETE /documents/{key}` | Delete with the delete token |
| `GET /healthz` | Health and storage stats |

Upload options can be sent as query parameters or as headers. Headers win when both are present.

| Query parameter | Header | Values |
|---|---|---|
| `ttl` | `X-Expire-After` | A duration such as `30m`, `24h` or `7d`. Clamped to `MIN_TTL`/`MAX_TTL`. |
| `burn` | `X-Burn-After-Read` | `true` or `false`. A burn paste is deleted by the first read of its raw text. |

Malformed values are rejected with `400` instead of being ignored. When `WRITE_TOKENS` is set, uploads must send `Authorization: Bearer <token>`. Clients that exceed the rate limit receive `429` with a `Retry-After` header.

### Configuration

All settings are optional environment variables.

| Variable | Default | Purpose |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | Address to listen on |
| `BASE_URL` | from request | Public URL used in links |
| `DATA_DIR` | `./data` | Where pastes are stored |
| `MAX_BODY_BYTES` | `5242880` | Upload size limit |
| `DEFAULT_TTL` | `168h` | Lifetime when none is given |
| `MIN_TTL` / `MAX_TTL` | `5m` / `720h` | Allowed lifetime range |
| `CACHE_SIZE_MB` | `64` | In-memory cache size |
| `RATE_LIMIT_RPS` / `RATE_LIMIT_BURST` | `2` / `10` | Per-IP rate limit |
| `TRUSTED_PROXIES` | none | Proxy CIDRs whose forwarding headers are trusted |
| `WRITE_TOKENS` | none | Bearer tokens required to upload |
| `DEDUPLICATE` | `true` | Reuse the key for identical content |

Behind a reverse proxy, set `BASE_URL` and `TRUSTED_PROXIES`. Browsers and CDNs may cache raw pastes for up to a year, even after a paste expires or is deleted.

Invalid values stop the server at startup with an error rather than being ignored. Durations accept Go syntax (`90m`, `36h`) plus whole days (`7d`).

### Running in production

- **Terminate TLS in front of Ravenbin** with a reverse proxy, and add `Strict-Transport-Security` there. Ravenbin itself speaks plain HTTP.
- **Tell Ravenbin which proxies to trust.** Without `TRUSTED_PROXIES`, every client behind your proxy shares one rate-limit bucket. Trust only networks that clients cannot reach directly, or they can spoof their address. Set `BASE_URL` to your public URL.
- **Public instance?** Set `WRITE_TOKENS` so only people you trust can upload. There is no storage quota: the limits are the per-paste size (`MAX_BODY_BYTES`), the lifetime cap (`MAX_TTL`) and the per-IP rate limit. Lower them, and watch `stored_bytes` in `/healthz`, if you accept anonymous uploads.
- **`/healthz` is public** and reports paste counts and storage sizes. Restrict it at the proxy if you do not want that visible.
- **Back up** by snapshotting `DATA_DIR`. Files are written atomically, and the index is rebuilt from the directory on start.

A minimal [Caddy](https://caddyserver.com) setup:

```caddyfile
paste.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

with `BASE_URL=https://paste.example.com` and `TRUSTED_PROXIES=127.0.0.1`. For nginx, keep `client_max_body_size` in line with `MAX_BODY_BYTES` and forward the client address:

```nginx
location / {
    client_max_body_size 5m;
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

## Contributing

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) to get a development environment running, and note that everyone taking part is expected to follow the [Code of Conduct](CODE_OF_CONDUCT.md). Notable changes are listed in the [changelog](CHANGELOG.md).

## Reporting Issues

Submit Ravenbin-specific issues and feature requests via [GitHub Issues](https://github.com/ravensrc/ravenbin/issues/new/choose).

To report a security vulnerability, please follow [SECURITY.md](SECURITY.md) and do not open a public issue.

## Attribution

RavenSRC Ravenbin is distributed under the MIT License (see [LICENSE](LICENSE)). It uses [klauspost/compress](https://github.com/klauspost/compress) for compression and [golang.org/x/time](https://pkg.go.dev/golang.org/x/time) for rate limiting, each under its own license.
