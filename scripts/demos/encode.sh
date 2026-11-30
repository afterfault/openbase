#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# encode.sh RAW_DIR MEDIA_DIR: turn the raw captures into README/docs media.
# MP4: H.264, yuv420p, faststart, no audio. Posters: PNG. Hero GIF: < 6 MB.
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

# The hero skips the first seconds (an empty session list while the dev server
# and tunnel start). mpdecimate then keeps one frame in three where nothing
# changes (a cold session start on a busy host, say), so still stretches play
# 3x and the loop stays near 12 s; the last frame is held for 3 s.
heroCut="trim=start=${DEMOS_HERO_SKIP:-2.5},fps=10,mpdecimate=max=2,setpts=N/(10*TB),tpad=stop_mode=clone:stop_duration=3"

declare -A clips=(
  [hero]=hero
  [terminal-wikipedia]=term-wikipedia
  [terminal-mdn]=term-mdn
  [mcp-coding-agent]=mcp
  [human-handoff]=handoff
  [fetch-search]=api
)
declare -A posterAt=([hero]=0.93 [terminal-wikipedia]=0.3 [terminal-mdn]=0.3 [mcp-coding-agent]=0.92 [human-handoff]=0.55 [fetch-search]=0.97)
for name in "${!clips[@]}"; do
  src="$raw/${clips[$name]}-raw.mp4"
  [ -f "$src" ] || { echo "skip $name: no $src" >&2; continue; }
  if [ "$name" = hero ]; then # recorded at 1600x900; see heroCut below
    mp4 "$src" "$media/$name.mp4" 1600 "$heroCut"
  else
    mp4 "$src" "$media/$name.mp4" 1280
  fi
  poster "$media/$name.mp4" "$media/$name.png" "$(at "$media/$name.mp4" "${posterAt[$name]}")"
done

# The hero GIF, shown at full width in the README: 10 fps, cut like the MP4,
# palette per clip. Smaller widths only if the GIF would pass 6 MB.
if [ -f "$raw/hero-raw.mp4" ]; then
  for w in 1600 1400 1200; do
    ffmpeg -loglevel error -y -i "$raw/hero-raw.mp4" -filter_complex \
      "$heroCut,scale=$w:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle" \
      "$media/hero.gif"
    [ "$(stat -c %s "$media/hero.gif")" -lt 6000000 ] && break
  done
fi

# OpenBase's own export from record_flow, as the agent received it.
[ -f "$raw/mcp/record-flow.mp4" ] && cp "$raw/mcp/record-flow.mp4" "$media/record-flow.mp4"

# Stills, 2560x1600.
[ -d "$raw/shots" ] && cp "$raw/shots/"*.png "$media/"
ls -la "$media"
du -sh "$media"