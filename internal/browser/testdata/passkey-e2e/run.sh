#!/bin/bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs TestPasskeyRelayEndToEnd inside the browser image (as root, with the
# repository at /repo, bun on the PATH, and the test binary built with
#   GOOS=linux go test -c -o internal/browser/testdata/passkey-e2e/browser.test ./internal/browser
# ). Browser A is the image's Chromium with the relay extension; browser B
# is PERSON_BIN (default: the same Chromium), the person's browser. For the
# override route, B needs the WebAuthenticationRemoteDesktopAllowedOrigins
# policy listing https://app.test, mounted into its policy directory, and a
# build that honours it (docs/passkeys.md). ROUTE: override (default) or
# related-origins, which makes rp.test accept app.test as an origin.
set -eu
H=/repo/internal/browser/testdata/passkey-e2e
W=/tmp/passkey-e2e
ROUTE=${ROUTE:-override}
mkdir -p "$W" && cd "$W"
cp "$H/rp.ts" "$H/package.json" "$W/"
bun install --silent >/dev/null
bun build "$H/embed-entry.ts" --format=iife --outfile="$W/embed.js" >/dev/null
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout key.pem -out cert.pem -days 1 \
  -subj /CN=rp.test -addext "subjectAltName=DNS:rp.test,DNS:app.test" 2>/dev/null
SPKI=$(openssl x509 -in cert.pem -pubkey -noout | openssl pkey -pubin -outform der | openssl dgst -sha256 -binary | base64)
COMMON=(--no-sandbox --no-first-run --no-default-browser-check --disable-gpu --password-store=basic
  "--host-resolver-rules=MAP rp.test 127.0.0.1,MAP app.test 127.0.0.1"
  "--ignore-certificate-errors-spki-list=$SPKI" --window-size=1000,700)
# Each browser on its own display: a page WebAuthn serves must be visible.
Xvfb :99 -screen 0 1280x800x24 >/dev/null 2>&1 &
Xvfb :98 -screen 0 1280x800x24 >/dev/null 2>&1 &
RELATED=0; [ "$ROUTE" = related-origins ] && RELATED=1
CERT_DIR=$W RP_RELATED=$RELATED bun "$W/rp.ts" >"$W/rp.log" 2>&1 &
sleep 1
DISPLAY=:99 chromium "${COMMON[@]}" --user-data-dir="$W/a" --remote-debugging-port=9222 \
  --load-extension=/repo/internal/passkey/ext --disable-extensions-except=/repo/internal/passkey/ext about:blank >"$W/a.log" 2>&1 &
DISPLAY=:98 ${PERSON_BIN:-chromium} "${COMMON[@]}" --user-data-dir="$W/b" --remote-debugging-port=9223 about:blank >"$W/b.log" 2>&1 &
sleep 3
echo "route $ROUTE, person's browser ${PERSON_BIN:-chromium}"
PASSKEY_E2E_A=http://127.0.0.1:9222 PASSKEY_E2E_B=http://127.0.0.1:9223 PASSKEY_E2E_RP=https://rp.test \
  PASSKEY_E2E_APP=https://app.test PASSKEY_E2E_ROUTE=$ROUTE \
  "$H/browser.test" -test.run TestPasskeyRelayEndToEnd -test.v -test.count=1
