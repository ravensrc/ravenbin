# Security Policy

## Supported versions

Security fixes are released for the **latest release** only. Please upgrade
before reporting a problem, and check the [changelog](CHANGELOG.md) for fixes
you may already have missed.

## Reporting a vulnerability

**Please do not open a public issue for a security problem.**

Report it privately through GitHub:
<https://github.com/ravensrc/ravenbin/security/advisories/new>

Include as much of the following as you can:

- the Ravenbin version (`ravenbin -version`) and how you run it
- the configuration involved (remove secrets such as `WRITE_TOKENS`)
- steps to reproduce, or a proof of concept
- the impact you believe it has

### What to expect

- We aim to acknowledge a report within **3 business days** and to give an
  initial assessment within **7 days**.
- We will keep you informed while a fix is prepared, and we ask that you keep
  the details private until a fixed release is available.
- Once fixed, we publish a GitHub security advisory and credit you if you
  wish.

## Scope

In scope: the Ravenbin server, the embedded web UI, the release binaries and
the container image. Examples: bypassing write or delete tokens, reading a
paste without its key, path traversal, script injection in the viewer, bypassing
the rate limiter or `TRUSTED_PROXIES` logic, or a single request that can
exhaust memory or disk.

Out of scope:

- Problems that need a misconfigured deployment, such as exposing the server
  without TLS or trusting a proxy network that clients can reach directly.
- Volumetric denial of service.
- Behaviour documented in the README, such as raw pastes being cacheable by
  browsers and CDNs, or identical uploads sharing one link.
- Vulnerabilities in dependencies that Ravenbin does not reach. Report those
  upstream.

For guidance on deploying Ravenbin safely, see
[Running in production](README.md#running-in-production).
