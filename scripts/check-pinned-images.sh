#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Fails when Kubernetes manifests (files, or stdin when none are given) use a
# moving image reference. Every image must carry an explicit tag other than
# "latest"; OpenBase's own images (ghcr.io/afterfault/) must use a release
# tag (vX.Y.Z), and every other image must also be pinned by digest. Any
# ":latest" anywhere in the manifests fails too, which also covers image
# references passed through environment variables.
set -euo pipefail

fail=0
report() { printf 'check-pinned-images: %s\n' "$*" >&2; fail=1; }

manifests="$(cat -- "$@")"
if grep -n ':latest\b' <<<"$manifests" >&2; then
  report 'manifests reference a :latest image'
fi
images="$(sed -nE 's/^[[:space:]-]*image:[[:space:]]*"?([^"[:space:]]+)"?[[:space:]]*$/\1/p' <<<"$manifests" | sort -u)"
[[ -n "$images" ]] || report 'no image references found'
while IFS= read -r image; do
  [[ -n "$image" ]] || continue
  name="${image%%@*}"
  last="${name##*/}"
  if [[ "$last" != *:* ]]; then
    report "$image has no tag"
    continue
  fi
  tag="${last##*:}"
  if [[ -z "$tag" || "$tag" == latest ]]; then
    report "$image uses a moving tag"
  elif [[ "$name" == ghcr.io/afterfault/* ]]; then
    [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || report "$image is not a release tag (vX.Y.Z)"
  elif ! [[ "$image" =~ @sha256:[0-9a-f]{64}$ ]]; then
    report "$image is not pinned by digest"
  fi
done <<<"$images"
exit "$fail"
