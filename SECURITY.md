# Security Policy

## Supported versions

OpenPortfolio is an early-stage single-user project. Security fixes are applied to the current `main` branch and to
the most recent release tag. Older commits and self-built images are not maintained.

| Version | Supported |
| --- | --- |
| `main` / latest release (`v0.1.x`) | yes |
| older releases | no |

## Reporting a vulnerability

Please **do not** open a public issue for a security problem.

Use one of these private channels:

1. **GitHub Security Advisories** (preferred): open the *Security* tab of this repository and choose
   *Report a vulnerability*. This keeps the report, the discussion and the fix private until a coordinated
   disclosure.
2. If advisories are unavailable, contact the maintainer through the repository owner profile and ask for a private
   channel. Do not include exploit details in a public message.

Helpful information:

- affected version, commit or image revision,
- the deployment mode (`production` or `development`, container or bare binary),
- a minimal reproduction or proof of concept,
- the impact you believe it has (data disclosure, authentication bypass, financial integrity, …).

## What to expect

- Acknowledgement as soon as possible, normally within a few days.
- An assessment of severity and a proposed handling plan.
- A fix on `main`, plus a coordinated disclosure date if a release is affected.
- Credit in the advisory if you want it.

## Scope

In scope:

- Authentication, session handling, CSRF and rate limiting
- Authorization boundaries of the API (`/api/v1/*`), the technical backup token and the planned `/mcp` endpoint
- Injection, path traversal and unsafe file handling in imports, receipts and backups
- Financial integrity: wrong balances, silently ignored values, non-deterministic calculations
- Backup and restore correctness, including interrupted restores
- Container hardening and secret handling
- Leakage of private financial data through caches, logs, error messages or the service worker

Out of scope (documented behaviour or user error):

- Running without the hardened production profile (for example as root, with a writable root filesystem, or with
  `OPENPORTFOLIO_ENV=development` reachable from an untrusted network)
- Misconfigured reverse proxies, missing TLS, or a proxy that is trusted via `OPENPORTFOLIO_TRUSTED_PROXIES` beyond
  its actual source address
- Physically insecure hosts, or an attacker who already has write access to the data directory or the Docker socket
- Denial of service by the global login rate limit (it is documented as a deliberate, non-data-affecting limit)
- Known functional limits that are documented instead of hidden: unverified broker/Parqet formats, locked Coinbase
  live mode, XIRR numeric limits, unconfirmed credit contract rules
- Third-party dependencies without a reachable exploit path in OpenPortfolio

## Secure deployment expectations

Every deployment that stores real financial data must at least:

1. run the hardened production profile (`docker-compose.prod.yml`),
2. terminate TLS in front of the container and bind the container port to loopback only,
3. configure a real owner password hash (Argon2id) and keep the hash file readable only by UID 10001,
4. keep the private env file and the owner-hash file outside the repository and outside the image,
5. have a verified backup plus at least one encrypted copy off the host, with a restore that was actually tested.

## Handling of secrets in the repository

This repository contains **synthetic data only**. Never commit real receipts, exports, account numbers, balances,
session data or credentials. Report any credential you believe was committed so that it can be rotated and removed
from the history.