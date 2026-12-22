# Security Policy

## Supported Versions

Only the latest release gets security fixes.

| Version | Supported |
|---------|-----------|
| 0.7.x   | Yes       |
| < 0.7   | No        |

## Reporting a Vulnerability

Do not open a public issue for a security problem. Report it privately through
GitHub: [Report a vulnerability](https://github.com/Cepat-Kilat-Teknologi/go-routeros/security/advisories/new).

Include:
- a description of the problem
- steps or code to reproduce it
- the impact you expect
- a suggested fix, if you have one

We aim to answer within 48 hours and to release a fix for critical issues
within 7 days.

## Using the library safely

This library handles router credentials and talks to network devices.

- Do not hardcode credentials. Read them from environment variables or a
  secret manager.
- Use TLS. See [docs/TLS_SETUP.md](docs/TLS_SETUP.md).
  - `api`: `api.WithTLS(true)` or `api.WithTLSConfig(&tls.Config{...})` (port 8729).
  - `rest`: pass a host starting with `https://`. A host without it uses plain HTTP.
- Leave `rest.WithHTTPFallback` off. With it, a request whose HTTPS
  handshake fails is sent again over plain HTTP, credentials included, and
  anyone who can break the handshake can force that. It is off by default
  since v0.5.0; earlier versions always did this retry.
- Verify certificates in production. Trust the router's CA instead of using
  `InsecureSkipVerify`; the TLS guide shows how for
  [both packages](docs/TLS_SETUP.md#verifying-the-routers-certificate).
- Disable plaintext services (`api` on 8728, `www` on 80) once TLS works.
- Restrict access to the management services with `/ip service set ... address=`.
- Keep RouterOS up to date.
