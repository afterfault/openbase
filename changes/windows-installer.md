### CLI

- Windows has a one-line install: `irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex`. Like install.sh it takes a release tag only, verifies the zip against SHA256SUMS and installs nothing on a mismatch, never asks for administrator rights, and adds its folder to the user PATH (`OPENBASE_NO_MODIFY_PATH=1` to skip). It can replace an openbase.exe that is running.
