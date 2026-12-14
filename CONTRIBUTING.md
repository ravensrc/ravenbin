# Contributing to Ravenbin

Thanks for helping improve Ravenbin! Bug reports, fixes, documentation and
well-scoped features are all welcome. By taking part you agree to follow the
[Code of Conduct](CODE_OF_CONDUCT.md).

**Found a security problem?** Do not open an issue. Follow
[SECURITY.md](SECURITY.md) instead.

## Before you start

- Search [existing issues](https://github.com/ravensrc/ravenbin/issues) first.
- For anything bigger than a small fix, open an issue or a discussion before
  writing code, so we can agree on the approach.
- Ravenbin is deliberately small: a single binary with no database and no
  external services. Changes that keep it that way are the easiest to accept.
  A new dependency needs a good reason.

## Development setup

You need Go 1.26 or newer. [golangci-lint](https://golangci-lint.run/welcome/install/)
is optional locally, but CI runs it.

```sh
git clone https://github.com/ravensrc/ravenbin.git
cd ravenbin
make run      # start the server on http://localhost:8080
make check    # go vet, golangci-lint and the tests with the race detector
```

Run `make help` to see every target. Data is stored in `./data` by default,
and is ignored by git.

### Project layout

| Path | Purpose |
|---|---|
| `cmd/ravenbin` | Entry point, flags, graceful shutdown |
| `internal/config` | Environment-variable configuration and validation |
| `internal/httpapi` | HTTP handlers, security headers, embedded web UI |
| `internal/ratelimit` | Client IP detection and the per-IP limiter |
| `internal/storage` | Index, cache, on-disk format and expiry |

## Making a change

1. Fork the repository and create a branch from `develop`.
2. Keep the change focused. Unrelated clean-ups belong in a separate pull
   request.
3. Add or update tests. Bug fixes should come with a test that fails without
   the fix. Run the suite with `make test`.
4. Run `make fmt` and `make check`.
5. Update the [README](README.md) if behaviour or configuration changes, and
   add a line under **Unreleased** in the [changelog](CHANGELOG.md).
6. Open a pull request and fill in the template.

### Code guidelines

- Format with `gofmt`. Keep exported identifiers documented.
- Reject malformed input with an error rather than silently ignoring it.
- The web UI inserts paste content only with `textContent` or text nodes. Never
  build HTML from paste content.
- Anything that handles keys, tokens or paths must validate input
  (`storage.ValidKey`) before touching the filesystem.
- Do not log paste content or tokens.

### Commit messages

Short, imperative subject lines are enough. A
[Conventional Commits](https://www.conventionalcommits.org/) prefix such as
`fix:`, `feat:` or `docs:` is welcome.

## Releases

Move the changes under `Unreleased` to a dated heading such as
`## [1.2.3] - YYYY-MM-DD` and update the comparison links. The release
workflow uses the matching section as the GitHub release notes.

Create `release/v1.2.3` from the tested `develop` commit. Push an annotated
`v1.2.3` tag at that same commit to publish binaries with GoReleaser and a
multi-architecture image at `ghcr.io/ravensrc/ravenbin`.

## License

By contributing, you agree that your contributions are licensed under the
[MIT License](LICENSE).
