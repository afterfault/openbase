#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Moves the change notes in changes/ into CHANGELOG.md at release time. Every
# changes/*.md except README.md is appended, in file-name order, to the end of
# the "## Unreleased" section, and then deleted. See changes/README.md.
#
# Usage: scripts/changes-collect.sh [repository root, default: this checkout]
set -euo pipefail
root="${1:-$(dirname "${BASH_SOURCE[0]}")/..}"
cd "$root"

changelog=CHANGELOG.md
[[ -f "$changelog" ]] || { echo "changes-collect: no $changelog in $PWD" >&2; exit 1; }
grep -qx '## Unreleased' "$changelog" || { echo "changes-collect: $changelog has no '## Unreleased' line" >&2; exit 1; }

fragments=()
while IFS= read -r f; do
	fragments+=("$f")
done < <(find changes -maxdepth 1 -type f -name '*.md' ! -name README.md 2>/dev/null | LC_ALL=C sort)
if [[ ${#fragments[@]} -eq 0 ]]; then
	echo "changes-collect: no change notes in changes/"
	exit 0
fi

notes=$(mktemp)
out=$(mktemp)
trap 'rm -f "$notes" "$out"' EXIT
for f in "${fragments[@]}"; do
	first=$(grep -m1 -v '^[[:space:]]*$' "$f" || true)
	if [[ "$first" != '### '* ]]; then
		echo "changes-collect: $f must start with a '### Heading' line" >&2
		exit 1
	fi
	# One blank line between notes; each note without its trailing blank lines.
	[[ -s "$notes" ]] && echo >> "$notes"
	awk 'NF { for (; blank > 0; blank--) print ""; print; seen = 1; next } seen { blank++ }' "$f" >> "$notes"
done

# Inside "## Unreleased", trailing blank lines are held back so the notes
# follow the section's last line after one blank line, and one blank line
# separates them from the next "## " section.
awk -v notes="$notes" '
function flush() {
	print ""
	while ((getline line < notes) > 0) print line
	close(notes)
	done = 1
}
in_section && /^## / { flush(); print ""; in_section = 0; print; next }
in_section && !NF { blank++; next }
in_section { for (; blank > 0; blank--) print ""; print; next }
$0 == "## Unreleased" && !done { in_section = 1 }
{ print }
END { if (in_section) flush() }
' "$changelog" > "$out"
cat "$out" > "$changelog"
rm -f "${fragments[@]}"
echo "changes-collect: moved ${#fragments[@]} change note(s) into $changelog"
