# Licensing

OpenBase is open source under two licenses, plus a commercial license from
Afterfault. This page explains in plain words which applies to what, and when
you need the commercial one. It is not legal advice; the license texts are what
count.

## Which license covers what

| Part | License |
| --- | --- |
| The server and everything that runs as the service: control plane, CDP gateway, session agent, browser and functions images, Docker, Kubernetes and Modal runtimes, operator, Helm chart, Compose files, dashboard, and the `openbase` command-line program | [AGPL-3.0-only](../LICENSE-AGPL-3.0) |
| Examples (`examples/`) and the Functions SDK that your function code imports (`images/functions/shim/`) | [Apache-2.0](../LICENSE-APACHE-2.0) |
| rrweb recorder bundle (`internal/agent/rrweb/`) | MIT, from its authors |
| Browserbase API reference copy (`spec/browserbase/`) | Browserbase's material, see [NOTICE](../NOTICE) |

Every source file says which of these it is under in an
`SPDX-License-Identifier` line at the top. The root [`LICENSE`](../LICENSE)
file has the same table.

### Why the command-line program is AGPL

`openbase` is one program: the same binary runs `openbase serve` (the server)
and the client commands (`up`, `login`, `term`, `functions deploy` and the
rest). Because it contains the server, it is under the AGPL as a whole. That
changes nothing for running it on your own machine; see the next section. If a
separate client-only program is split out later, it can be Apache-2.0
([DECISIONS](DECISIONS.md)).

### Talking to OpenBase from your code

Your agents talk to OpenBase over its HTTP API and the Chrome DevTools
Protocol, using Browserbase's SDKs, Playwright, Puppeteer, Stagehand,
browser-use or any other client. Calling a server over the network does not put
your code under the AGPL. Code you copy from `examples/` is Apache-2.0, and
functions you deploy import the Apache-2.0 SDK.

## What the AGPL means for you

The AGPL is the GPL with one added rule: if you **modify** OpenBase and let
people use your modified version **over a network**, you must offer those
people the complete source code of your modified version, under the AGPL.

- **Running OpenBase unmodified**, for yourself, your company or your
  customers: no obligation beyond keeping the license and notices intact.
- **Modifying it for internal use only**, where only your own staff use it: no
  obligation to publish. (Contractors and other companies count as other
  people.)
- **Modifying it and offering it to others** (as a hosted service, inside a
  product, or to customers who reach it over a network): you must give those
  users the source of your modified version under the AGPL, including your
  changes.
- **Distributing it** (shipping binaries or images to someone else): the usual
  GPL rule applies, so you pass on the source and the same license.

### Cloud and hosting providers

Offering OpenBase as a hosted service is allowed under the AGPL. If you change
it in any way (patches, integrations built into it, a different dashboard), the
users of your service are entitled to the source of everything that makes up
your modified version, under the AGPL. Providers that do not want that use the
commercial license.

## When you need the commercial license

Consider the [commercial license](../COMMERCIAL-LICENSE.md) if you want to:

- modify OpenBase and offer it to others without publishing your changes;
- build it into a product you sell without that product's OpenBase parts being
  under the AGPL;
- self-host it in a company whose policy does not allow AGPL software.

The commercial license is a written agreement with Afterfault; its terms are
set in that agreement. Contact: licensing@afterfault.com.
<!-- TODO(owner): confirm licensing@afterfault.com is the address to publish before this repository goes public. -->

## Contributing

Outside contributions are accepted under the [Contributor License
Agreement](../CLA.md) (and, for organizations, the [corporate
agreement](../CLA-CORPORATE.md)). You keep the copyright in what you write; the
agreement lets Afterfault distribute it under the AGPL, the Apache-2.0 parts'
license and the commercial license, and includes a patent license. A bot asks
for the signature on your first pull request
([CONTRIBUTING.md](../CONTRIBUTING.md#license-and-contributor-license-agreement)).

## Headers and the CI check

`make license-check` (also run by `go test ./...` and in CI) fails when:

- a source file has no `SPDX-License-Identifier`, more than one, or the wrong
  one for its directory;
- an Apache-2.0 file imports AGPL code (Go packages of this module, or relative
  imports in TypeScript and JavaScript), which would make it a combined work
  under the AGPL;
- a `package.json` or `pyproject.toml` declares a license different from its
  directory.

`make license-fix` adds the header to new files. It never changes a header
that names the wrong license: moving code from one license to another is a
decision for a person. The covered file types are Go, TypeScript, JavaScript,
Python, shell, Ruby, PowerShell, SQL, CSS, HTML, Dockerfiles and Makefiles.
YAML, JSON, Markdown, lock files and media carry no header; they follow the
license of their directory. The rules live in
[`scripts/spdx/check.go`](../scripts/spdx/check.go).

Release archives of `openbase` ship the AGPL text as `LICENSE` together with
`NOTICE`, and every image carries an `org.opencontainers.image.licenses`
label.
