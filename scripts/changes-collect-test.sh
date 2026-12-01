#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Checks scripts/changes-collect.sh on a scratch copy: notes land at the end of
# "## Unreleased" in file-name order, the next section is untouched, the notes
# are deleted, README.md stays, and a note without a heading is refused.
set -euo pipefail
script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/changes-collect.sh"
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
fail() { echo "changes-collect-test: $*" >&2; exit 1; }

mkdir "$dir/changes"
cat > "$dir/CHANGELOG.md" <<'EOF'
# Changelog

## Unreleased

### Existing

- Already here.

## v0.1.0

- Old.
EOF
printf '# Change notes\n' > "$dir/changes/README.md"
printf '### Zeta\n\n- Last by name.\n\n\n' > "$dir/changes/zeta.md"
printf '\n### Alpha\n\n- First by name,\n  wrapped.\n' > "$dir/changes/alpha.md"
"$script" "$dir" > /dev/null

cat > "$dir/want" <<'EOF'
# Changelog

## Unreleased

### Existing

- Already here.

### Alpha

- First by name,
  wrapped.

### Zeta

- Last by name.

## v0.1.0

- Old.
EOF
diff -u "$dir/want" "$dir/CHANGELOG.md" || fail "CHANGELOG.md differs from the expected result"
[[ -f "$dir/changes/README.md" ]] || fail "README.md was deleted"
[[ ! -e "$dir/changes/alpha.md" && ! -e "$dir/changes/zeta.md" ]] || fail "notes were not deleted"

# Nothing to move: no change.
cp "$dir/CHANGELOG.md" "$dir/before"
"$script" "$dir" > /dev/null
diff -q "$dir/before" "$dir/CHANGELOG.md" > /dev/null || fail "a run without notes changed CHANGELOG.md"

# Unreleased as the last section.
printf '# Changelog\n\n## Unreleased\n\n- Loose.\n' > "$dir/CHANGELOG.md"
printf '### Only\n\n- One.\n' > "$dir/changes/only.md"
"$script" "$dir" > /dev/null
printf '# Changelog\n\n## Unreleased\n\n- Loose.\n\n### Only\n\n- One.\n' | diff -u - "$dir/CHANGELOG.md" || fail "last-section result differs"

# A note without a heading is refused and nothing changes.
cp "$dir/CHANGELOG.md" "$dir/before"
printf -- '- No heading.\n' > "$dir/changes/bad.md"
if "$script" "$dir" 2> /dev/null; then fail "a note without a heading was accepted"; fi
diff -q "$dir/before" "$dir/CHANGELOG.md" > /dev/null || fail "a refused run changed CHANGELOG.md"
[[ -f "$dir/changes/bad.md" ]] || fail "a refused note was deleted"
echo "changes-collect-test: ok"
