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

# The hero (hero.mjs, recorded at 1600x1000) starts with four agents already on
# their pages. It plays at 1.25x so the loop stays under 20 s; mpdecimate
# drops frames where nothing changes, and the last frame is held for 2 s.
heroCut="trim=start=${DEMOS_HERO_SKIP:-0.3},setpts=PTS/1.25,fps=12,mpdecimate=max=3,setpts=N/(12*TB),tpad=stop_mode=clone:stop_duration=2"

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
  if [ "$name" = hero ]; then # recorded at 1600x1000; see heroCut above
    mp4 "$src" "$media/$name.mp4" 1600 "$heroCut"
  else
    mp4 "$src" "$media/$name.mp4" 1280
  fi
  poster "$media/$name.mp4" "$media/$name.png" "$(at "$media/$name.mp4" "${posterAt[$name]}")"
done

# The hero GIF, shown at full width in the README: 12 fps, cut like the MP4,
# one 256-colour palette for the clip. The palette also counts 4 s of the last
# frame (hero-final.png), so its few green and blue marks keep their colour.
# Smaller widths only if the GIF would pass 8 MB.
if [ -f "$raw/hero-raw.mp4" ]; then
  for w in 1600 1400 1200; do
    h=$((w * 10 / 16))
    ffmpeg -loglevel error -y -i "$raw/hero-raw.mp4" -loop 1 -t 4 -i "$raw/hero-final.png" -filter_complex \
      "[0]$heroCut,scale=$w:$h:flags=lanczos,format=rgb24,setsar=1,split[v1][v2];[1]fps=12,scale=$w:$h:flags=lanczos,format=rgb24,setsar=1[f];[v1][f]concat=n=2:v=1[c];[c]palettegen=max_colors=256:stats_mode=full[p];[v2][p]paletteuse=dither=none:diff_mode=rectangle" \
      "$media/hero.gif"
    [ "$(stat -c %s "$media/hero.gif")" -lt 8000000 ] && break
  done
fi

# OpenBase's own export from record_flow, as the agent received it.
[ -f "$raw/mcp/record-flow.mp4" ] && cp "$raw/mcp/record-flow.mp4" "$media/record-flow.mp4"

# Stills, 2560x1600.
[ -d "$raw/shots" ] && cp "$raw/shots/"*.png "$media/"
ls -la "$media"
du -sh "$media"