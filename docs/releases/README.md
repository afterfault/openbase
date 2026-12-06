# Release notes

Each release's notes are in `<tag>.md` here; the release workflow
(`.github/workflows/release.yml`) uses that file as the GitHub release's text
when it exists. [CHANGELOG.md](../../CHANGELOG.md) has every change.

## What a release publishes

- **Images**, on ghcr.io: `afterfault/openbase` (control plane),
  `afterfault/openbase-browser` and `afterfault/openbase-functions`, each
  tagged with the release and `latest`. Each tag is a manifest list with a
  linux/amd64 and a linux/arm64 image; Docker pulls the host's own, so Apple
  Silicon Macs and arm64 Linux hosts (Graviton, Ampere) run them natively. The
  workflow fails unless each list holds exactly those two platforms.
  `images.txt` lists each tag with the manifest list's digest
  (`ghcr.io/afterfault/openbase:vX.Y.Z@sha256:...`); pinning that digest
  still lets Docker pick the architecture. To pin one architecture, take its
  digest from `docker buildx imagetools inspect <image>:<tag>`.
- **The CLI** for macOS (arm64, amd64), Linux (amd64, arm64) and Windows
  (amd64, arm64), with `install.sh` and `install.ps1`, which pick the
  machine's own architecture (an Apple Silicon Mac gets the arm64 build also
  from a terminal under Rosetta), and a Homebrew formula.
- **Deployment bundles**: the compose bundle, the Helm chart and the
  operator manifests, all pinned to the release's image tags.
- `SHA256SUMS` over every asset.

The browser image's Chromium is the same Debian build on both
architectures; see [the browser image](../browser-image.md#architectures).
