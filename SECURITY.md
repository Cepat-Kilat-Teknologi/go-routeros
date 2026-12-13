# Security Policy

## Supported Versions

Only the latest release gets security fixes.

| Version | Supported |
|---------|-----------|
| 0.4.x   | ✅        |
| < 0.4   | ❌        |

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

- **Do not hardcode credentials.** Read them from environment variables or a
  secret manager.
- **Use TLS.** See [docs/TLS_SETUP.md](docs/TLS_SETUP.md).
  - `api`: `api.WithTLS(true)` or `api.WithTLSConfig(&tls.Config{...})` (port 8729).
  - `rest`: pass a host starting with `https://`. A host without it uses plain HTTP.
- **Know the `rest` HTTP fallback.** If an HTTPS request fails with a TLS
  handshake error, the `rest` client sends it again over plain HTTP, with the
  credentials. Make sure HTTPS works on the router, or disable the `www`
  service so the fallback cannot succeed.
- **Verify certificates in production.** Trust the router's CA instead of
  using `InsecureSkipVerify`.
- **Disable plaintext services** (`api` on 8728, `www` on 80) once TLS works.
- **Restrict access** to the management services with `/ip service set ... address=`.
- **Keep RouterOS up to date.**
