# Security policy

OpenBase runs untrusted web content for untrusted automation code, so isolation
bugs are the most serious class of defect we can ship. We treat them that way.

## Reporting a vulnerability

Report vulnerabilities privately through GitHub's
[private vulnerability reporting](https://github.com/afterfault/openbase/security/advisories/new)
for this repository, or email SECURITY_CONTACT_EMAIL. Do not open a public
issue.

Please include the version or commit, your deployment shape (Docker Compose,
Kubernetes, runtime class), steps to reproduce, and the impact you observed.
We acknowledge reports within 3 business days and keep you informed until a fix
ships. We credit reporters in the advisory unless you prefer otherwise.

## Supported versions

| Version | Security fixes |
| --- | --- |
| Latest release (0.3.x) | Yes |
| `main` | Yes; fixes land here first |
| Older releases (0.1.x) | No; upgrade to the latest release |

Until 1.0, only the latest minor release gets security fixes, as a new patch
release. Release notes name the advisories each release fixes.

## What is in scope

- Escaping a session sandbox to the host or to another session
- Reading another session's or project's data: cookies, contexts, downloads,
  recordings, logs
- Authentication or authorization bypass on the REST API or the CDP gateway
- Leaking API keys, signing keys or agent tokens through responses or logs
- Reaching services on the internal network from inside a session

Chromium vulnerabilities themselves belong to the
[Chromium project](https://www.chromium.org/Home/chromium-security/reporting-security-bugs/).
Tell us too if OpenBase ships an affected version: we aim to publish a patched
browser image within 72 hours of a Chromium stable security release.

## Out of scope

- Attacks that need control of the host, the Docker socket, the Kubernetes
  cluster admin or the database, which the deployment guidance below treats as
  trusted
- Denial of service by an authenticated admin key against its own deployment
- Vulnerabilities in the websites a session visits
- Scanner output without a demonstrated impact on OpenBase

## Deployment guidance

The single-node runtime controls Docker through its socket, which is equivalent
to root on that host. Run OpenBase on a host dedicated to it, keep the API
behind TLS, and do not expose Postgres or object storage to the session network.
`docs/ARCHITECTURE.md` lists every isolation boundary and how it is enforced.
[`docs/security-model.md`](docs/security-model.md) explains, for a security
review, who can reach a running browser, what is kept of a session, what an
operator can and cannot see, and what each runtime guarantees. For hosted,
multi-tenant use, run sessions under gVisor or in microVMs.
