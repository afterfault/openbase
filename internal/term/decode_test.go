// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Decoders for the protocols the encoders write, so tests can check pixels
// rather than only bytes.

type kittyImage struct {
	ID, W, H, Col, Row, Cols, Rows int
	Pix                            []byte
}

var cup = regexp.MustCompile(`^\x1b\[(\d+);(\d+)H`)

// decodeKitty replays kitty graphics output and returns the images it placed.
func decodeKitty(out []byte) (map[int]kittyImage, error) {
	images := map[int]kittyImage{}
	col, row := 0, 0
	var cur *kittyImage
	var payload strings.Builder
	for len(out) > 0 {
		if m := cup.FindSubmatch(out); m != nil {
			row, _ = strconv.Atoi(string(m[1]))
			col, _ = strconv.Atoi(string(m[2]))
			out = out[len(m[0]):]
			continue
		}
		if !bytes.HasPrefix(out, []byte("\x1b_G")) {
			out = out[1:]
			continue
		}
		end := bytes.Index(out, []byte("\x1b\\"))
		if end < 0 {
			return nil, fmt.Errorf("unterminated APC")
		}
		body := string(out[3:end])
		out = out[end+2:]
		keys, data, _ := strings.Cut(body, ";")
		kv := map[string]string{}
		for _, p := range strings.Split(keys, ",") {
			k, v, _ := strings.Cut(p, "=")
			kv[k] = v
		}
		if kv["a"] == "d" {
			id, _ := strconv.Atoi(kv["i"])
			delete(images, id)
			continue
		}
		if cur == nil {
			atoi := func(k string) int { n, _ := strconv.Atoi(kv[k]); return n }
			cur = &kittyImage{ID: atoi("i"), W: atoi("s"), H: atoi("v"), Col: col - 1, Row: row - 1, Cols: atoi("c"), Rows: atoi("r")}
			if kv["f"] != "24" || kv["o"] != "z" || kv["C"] != "1" {
				return nil, fmt.Errorf("unexpected keys %q", keys)
			}
		}
		payload.WriteString(data)
		if kv["m"] == "0" {
			raw, err := base64.StdEncoding.DecodeString(payload.String())
			if err != nil {
				return nil, err
			}
			zr, err := zlib.NewReader(bytes.NewReader(raw))
			if err != nil {
				return nil, err
			}
			if cur.Pix, err = io.ReadAll(zr); err != nil {
				return nil, err
			}
			if len(cur.Pix) != cur.W*cur.H*3 {
				return nil, fmt.Errorf("image %d: %d bytes for %dx%d", cur.ID, len(cur.Pix), cur.W, cur.H)
			}
			images[cur.ID] = *cur
			cur = nil
			payload.Reset()
		}
	}
	return images, nil
}

// decodeSixel renders one sixel image; unset pixels stay -1.
func decodeSixel(data []byte) (w, h int, pix [][3]int, err error) {
	s := string(data)
	start := strings.Index(s, "q")
	if !strings.HasPrefix(s, "\x1bP") || start < 0 || !strings.HasSuffix(s, "\x1b\\") {
		return 0, 0, nil, fmt.Errorf("not a sixel image")
	}
	s = s[start+1 : len(s)-2]
	if !strings.HasPrefix(s, "\"") {
		return 0, 0, nil, fmt.Errorf("no raster attributes")
	}
	end := strings.IndexAny(s, "#!-$?")
	var a, b int
	if _, err = fmt.Sscanf(s[1:end], "%d;%d;%d;%d", &a, &b, &w, &h); err != nil {
		return 0, 0, nil, err
	}
	s = s[end:]
	pix = make([][3]int, w*h)
	for i := range pix {
		pix[i] = [3]int{-1, -1, -1}
	}
	palette := map[int][3]int{}
	x, band, color := 0, 0, 0
	num := func() int {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		n, _ := strconv.Atoi(s[:i])
		s = s[i:]
		return n
	}
	for len(s) > 0 {
		c := s[0]
		switch {
		case c == '#':
			s = s[1:]
			color = num()
			if len(s) > 0 && s[0] == ';' {
				var parts [4]int
				for i := range parts {
					s = s[1:]
					parts[i] = num()
				}
				palette[color] = [3]int{parts[1], parts[2], parts[3]}
			}
		case c == '$':
			x, s = 0, s[1:]
		case c == '-':
			x, band, s = 0, band+1, s[1:]
		case c == '!' || (c >= 63 && c <= 126):
			n := 1
			if c == '!' {
				s = s[1:]
				n = num()
				c = s[0]
			}
			s = s[1:]
			bits := int(c) - 63
			for range n {
				for dy := range 6 {
					y := band*6 + dy
					if bits&(1<<dy) != 0 && x < w && y < h {
						pix[y*w+x] = palette[color]
					}
				}
				x++
			}
		default:
			return 0, 0, nil, fmt.Errorf("unexpected %q", c)
		}
	}
	return w, h, pix, nil
}
