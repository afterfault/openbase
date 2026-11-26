#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# encode.sh RAW_DIR MEDIA_DIR: turn the raw captures into README/docs media.
# MP4: H.264, yuv420p, faststart, no audio. Posters: PNG. Hero GIF: < 4 MB.
set -euo pipefail
raw=${1:?raw dir}
media=${2:?media dir}
mkdir -p "$media"

mp4() { # in out width [extra filters]
  ffmpeg -loglevel error -y -i "$1" -vf "scale=$3:-2:flags=lanczos${4:+,$4},format=yuv420p" \
    -c:v libx264 -preset slow -crf 24 -tune stillimage -r 30 -movflags +faststart -an "$2"
}
poster() { # in out time
  ffmpeg -loglevel error -y -ss "$3" -i "$1" -frames:v 1 -update 1 "$2"
}
dur() { ffprobe -v error -show_entries format=duration -of csv=p=0 "$1"; }
at() { awk -v d="$(dur "$1")" -v f="$2" 'BEGIN { printf "%.2f", d * f }'; }

declare -A clips=(
  [hero]=hero
  [terminal-wikipedia]=term-wikipedia
  [terminal-mdn]=term-mdn
  [mcp-coding-agent]=mcp
  [human-handoff]=handoff
  [fetch-search]=api
)
declare -A posterAt=([hero]=0.8 [terminal-wikipedia]=0.3 [terminal-mdn]=0.3 [mcp-coding-agent]=0.92 [human-handoff]=0.55 [fetch-search]=0.97)
for name in "${!clips[@]}"; do
  src="$raw/${clips[$name]}-raw.mp4"
  [ -f "$src" ] || { echo "skip $name: no $src" >&2; continue; }
  mp4 "$src" "$media/$name.mp4" 1280
  poster "$media/$name.mp4" "$media/$name.png" "$(at "$src" "${posterAt[$name]}")"
done

# The hero GIF, for places that do not play video. Palette per clip, 10 fps.
if [ -f "$raw/hero-raw.mp4" ]; then
  for w in 800 720 640; do
    ffmpeg -loglevel error -y -i "$raw/hero-raw.mp4" -filter_complex \
      "fps=10,scale=$w:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=5:diff_mode=rectangle" \
      "$media/hero.gif"
    [ "$(stat -c %s "$media/hero.gif")" -lt 4000000 ] && break
  done
fi

# OpenBase's own export from record_flow, as the agent received it.
[ -f "$raw/mcp/record-flow.mp4" ] && cp "$raw/mcp/record-flow.mp4" "$media/record-flow.mp4"

# Stills, 2560x1600.
[ -d "$raw/shots" ] && cp "$raw/shots/"*.png "$media/"
ls -la "$media"
du -sh "$media"
