#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Installs the Chrome for Testing build the real-browser tests use on a
# GitHub-hosted runner, pinned by version and SHA-256, and points
# OPENBASE_TEST_CHROME at it for the rest of the job.
set -euo pipefail

CFT_VERSION=156.0.8078.80
CFT_SHA256=b711c720f774be355197f32edf37e0651418ba036d92446ee2da19ac017540a7

dir=${RUNNER_TEMP:?RUNNER_TEMP is set on GitHub runners}
curl -fsSLo "$dir/cft.zip" "https://storage.googleapis.com/chrome-for-testing-public/$CFT_VERSION/linux64/chrome-linux64.zip"
echo "$CFT_SHA256  $dir/cft.zip" | sha256sum -c -
unzip -q -o "$dir/cft.zip" -d "$dir"
# Ubuntu 24.04 blocks unprivileged user namespaces through AppArmor, and
# Chromium's sandbox needs them.
sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
echo "OPENBASE_TEST_CHROME=$dir/chrome-linux64/chrome" >> "${GITHUB_ENV:?}"
