// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"math"
	"math/rand/v2"
	"time"
	"unicode/utf8"
)

// Pace is how input is paced (docs/stealth.md, "Input"). At PaceHuman the pointer travels a
// curved path to its target instead of jumping there, clicks land near an
// element's center rather than exactly on it, text is typed key by key at a
// person's pace, and scrolling comes in wheel steps (browserSettings.humanInput).
// PaceBrisk, the default of a stealth session, sends the same events with
// short waits: a page sees a pointer arrive, a button held and keys pressed,
// at a small cost in time. PaceInstant sends the fewest events at once, which
// is fastest and what tests want.
type Pace int32

// The paces, slowest last.
const (
	PaceInstant Pace = iota
	PaceBrisk
	PaceHuman
)

// briskTyping is the longest text PaceBrisk types key by key; a longer one
// goes in at once, as a paste does.
const briskTyping = 64

// SetPace sets how this connection paces its input.
func (b *Browser) SetPace(p Pace) { b.pace.Store(int32(p)) }

func (b *Browser) paced() Pace { return Pace(b.pace.Load()) }

func (b *Browser) rnd() *rand.Rand {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rand == nil {
		b.rand = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())) //nolint:gosec // input timing, not secrets
	}
	return b.rand
}

// between returns a number in [lo, hi).
func (b *Browser) between(lo, hi float64) float64 {
	r := b.rnd()
	b.mu.Lock()
	defer b.mu.Unlock()
	return lo + r.Float64()*(hi-lo)
}

// pause waits lo to hi milliseconds at PaceHuman, a fifth of that at
// PaceBrisk, and not at all at PaceInstant.
func (b *Browser) pause(ctx context.Context, lo, hi float64) {
	switch b.paced() {
	case PaceInstant:
		return
	case PaceBrisk:
		lo, hi = lo/5, hi/5
	}
	t := time.NewTimer(time.Duration(b.between(lo, hi) * float64(time.Millisecond)))
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// keyPause is pause between key events, shorter at PaceBrisk: a text has
// many more of them than a click.
func (b *Browser) keyPause(ctx context.Context, lo, hi float64) {
	if b.paced() == PaceBrisk {
		lo, hi = lo/2, hi/2
	}
	b.pause(ctx, lo, hi)
}

// aim moves a click point a few pixels off center when input is paced.
func (b *Browser) aim(x, y float64) (float64, float64) {
	if b.paced() == PaceInstant {
		return x, y
	}
	return x + b.between(-3, 3), y + b.between(-3, 3)
}

type point struct{ x, y float64 }

// humanPath is a pointer path from a to z: a cubic Bézier bowed to one side,
// with more points over longer distances (at most most) and slower ends than
// middle.
func humanPath(a, z point, most int, r func(lo, hi float64) float64) []point {
	dx, dy := z.x-a.x, z.y-a.y
	dist := math.Hypot(dx, dy)
	if dist < 1 {
		return []point{z}
	}
	n := int(math.Min(float64(most), math.Max(8, dist/25)))
	// Control points off the straight line, on the same side.
	nx, ny := -dy/dist, dx/dist
	bow := r(0.05, 0.25) * dist
	if r(0, 1) < 0.5 {
		bow = -bow
	}
	c1 := point{a.x + dx*r(0.2, 0.4) + nx*bow, a.y + dy*r(0.2, 0.4) + ny*bow}
	c2 := point{a.x + dx*r(0.6, 0.8) + nx*bow*r(0.3, 0.9), a.y + dy*r(0.6, 0.8) + ny*bow*r(0.3, 0.9)}
	out := make([]point, 0, n)
	for i := 1; i <= n; i++ {
		u := float64(i) / float64(n)
		t := u * u * (3 - 2*u) // ease in and out
		m := 1 - t
		out = append(out, point{
			m*m*m*a.x + 3*m*m*t*c1.x + 3*m*t*t*c2.x + t*t*t*z.x,
			m*m*m*a.y + 3*m*m*t*c1.y + 3*m*t*t*c2.y + t*t*t*z.y,
		})
	}
	out[len(out)-1] = z
	return out
}

// moveTo moves the pointer to x, y: along a path when input is paced.
func (b *Browser) moveTo(ctx context.Context, tab *Tab, x, y float64) error {
	b.mu.Lock()
	from, seen := b.pointer, b.pointerSet
	b.pointer, b.pointerSet = point{x, y}, true
	b.mu.Unlock()
	most := 40
	switch b.paced() {
	case PaceInstant:
		return b.mouse(ctx, tab, "mouseMoved", x, y, nil)
	case PaceBrisk:
		most = 10
	}
	if !seen {
		// A pointer enters from somewhere, not from the corner.
		from = point{x + b.between(-300, 300), y + b.between(80, 260)}
	}
	for _, p := range humanPath(from, point{x, y}, most, b.between) {
		if err := b.mouse(ctx, tab, "mouseMoved", p.x, p.y, nil); err != nil {
			return err
		}
		b.pause(ctx, 6, 18)
	}
	return nil
}

// insert puts text in the focused element: all at once, or key by key when
// input is paced, each key with the code, key code and Shift a US keyboard
// sends for it.
func (b *Browser) insert(ctx context.Context, tab *Tab, text string) error {
	pace := b.paced()
	if pace == PaceInstant || pace == PaceBrisk && utf8.RuneCountInString(text) > briskTyping {
		return b.call(ctx, tab, "Input.insertText", map[string]any{"text": text}, nil)
	}
	shifted := false
	shift := func(on bool) error {
		if on == shifted {
			return nil
		}
		shifted = on
		ev := map[string]any{"type": "keyUp", "key": "Shift", "code": "ShiftLeft", "windowsVirtualKeyCode": 16, "location": 1}
		if on {
			ev["type"], ev["modifiers"] = "rawKeyDown", shiftBit
		}
		if err := b.call(ctx, tab, "Input.dispatchKeyEvent", ev, nil); err != nil {
			return err
		}
		b.keyPause(ctx, 20, 60)
		return nil
	}
	for _, ch := range text {
		if ch == '\n' {
			if err := shift(false); err != nil {
				return err
			}
			if err := b.press(ctx, tab, "Enter"); err != nil {
				return err
			}
		} else if k, ok := keyFor(ch); !ok {
			// Not on the keyboard: composed, so it arrives with no key of its own.
			if err := shift(false); err != nil {
				return err
			}
			if err := b.call(ctx, tab, "Input.insertText", map[string]any{"text": string(ch)}, nil); err != nil {
				return err
			}
		} else {
			if err := shift(k.modifiers&shiftBit != 0); err != nil {
				return err
			}
			ev := map[string]any{"type": "keyDown", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.keyCode, "modifiers": k.modifiers, "text": k.text, "unmodifiedText": k.text}
			if err := b.call(ctx, tab, "Input.dispatchKeyEvent", ev, nil); err != nil {
				return err
			}
			b.keyPause(ctx, 20, 70)
			if err := b.call(ctx, tab, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.keyCode, "modifiers": k.modifiers}, nil); err != nil {
				return err
			}
		}
		if pace == PaceHuman && (ch == ' ' || b.between(0, 1) < 0.05) {
			b.pause(ctx, 150, 400) // between words, and now and then
		} else {
			b.keyPause(ctx, 40, 140)
		}
	}
	return shift(false)
}

// wheel scrolls by dx, dy: in one event, or in wheel-notch steps when
// input is paced.
func (b *Browser) wheel(ctx context.Context, tab *Tab, x, y, dx, dy float64) error {
	if b.paced() == PaceInstant {
		return b.mouse(ctx, tab, "mouseWheel", x, y, map[string]any{"deltaX": dx, "deltaY": dy})
	}
	steps := int(math.Max(1, math.Ceil(math.Max(math.Abs(dx), math.Abs(dy))/100)))
	for i := range steps {
		sx, sy := dx/float64(steps), dy/float64(steps)
		if i == steps-1 {
			sx, sy = dx-sx*float64(steps-1), dy-sy*float64(steps-1)
		}
		if err := b.mouse(ctx, tab, "mouseWheel", x, y, map[string]any{"deltaX": sx, "deltaY": sy}); err != nil {
			return err
		}
		b.pause(ctx, 30, 90)
	}
	return nil
}
