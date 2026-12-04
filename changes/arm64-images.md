### arm64 images

- The control plane, browser and functions images are published for
  linux/arm64 next to linux/amd64, as one multi-arch tag, so Apple Silicon
  Macs and arm64 Linux hosts (such as Graviton) run OpenBase natively. The
  browser image ships the same Debian Chromium build on both architectures.
- `openbase up` pulls an image again for Docker's own architecture when the
  local copy is for another one (such as an amd64 image pulled before arm64
  builds existed), and keeps the local copy when the registry has no build
  for it.
- `install.sh` installs the arm64 build on an Apple Silicon Mac also from a
  terminal running under Rosetta, and `install.ps1` the arm64 build on
  Windows on Arm also from an emulated x64 PowerShell.
- A daily workflow moves the browser image's Chromium to Debian's newest
  build for both architectures and opens a pull request with the change.
