// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"math"
	"math/rand/v2"
	"time"
)

// Human input (browserSettings.humanInput, docs/stealth.md): the pointer
// travels a curved path to its target instead of jumping there, clicks
// land near an element's center rather than exactly on it, text is typed
// key by key at a person's pace, and scrolling comes in wheel steps. Off,
// input goes in at once, which is faster and what tests want.

// SetHuman turns human-paced input on or off for this connection.
func (b *Browser) SetHuman(on bool) { b.human.Store(on) }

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

// pause waits lo to hi milliseconds when input is human-paced.
func (b *Browser) pause(ctx context.Context, lo, hi float64) {
	if !b.human.Load() {
		return
	}
	t := time.NewTimer(time.Duration(b.between(lo, hi) * float64(time.Millisecond)))
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// aim moves a click point a few pixels off center when input is human.
func (b *Browser) aim(x, y float64) (float64, float64) {
	if !b.human.Load() {
		return x, y
	}
	return x + b.between(-3, 3), y + b.between(-3, 3)
}

type point struct{ x, y float64 }

// humanPath is a pointer path from a to z: a cubic Bézier bowed to one side,
// with more points over longer distances and slower ends than middle.
func humanPath(a, z point, r func(lo, hi float64) float64) []point {
	dx, dy := z.x-a.x, z.y-a.y
	dist := math.Hypot(dx, dy)
	if dist < 1 {
		return []point{z}
	}
	n := int(math.Min(40, math.Max(8, dist/25)))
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

// moveTo moves the pointer to x, y: along a path when input is human.
func (b *Browser) moveTo(ctx context.Context, tab *Tab, x, y float64) error {
	b.mu.Lock()
	from, seen := b.pointer, b.pointerSet
	b.pointer, b.pointerSet = point{x, y}, true
	b.mu.Unlock()
	if !b.human.Load() {
		return b.mouse(ctx, tab, "mouseMoved", x, y, nil)
	}
	if !seen {
		// A pointer enters from somewhere, not from the corner.
		from = point{x + b.between(-300, 300), y + b.between(80, 260)}
	}
	for _, p := range humanPath(from, point{x, y}, b.between) {
		if err := b.mouse(ctx, tab, "mouseMoved", p.x, p.y, nil); err != nil {
			return err
		}
		b.pause(ctx, 6, 18)
	}
	return nil
}

// insert puts text in the focused element: all at once, or key by key at
// a typist's pace when input is human.
func (b *Browser) insert(ctx context.Context, tab *Tab, text string) error {
	if !b.human.Load() {
		return b.call(ctx, tab, "Input.insertText", map[string]any{"text": text}, nil)
	}
	for _, ch := range text {
		s := string(ch)
		if ch == '\n' {
			if err := b.press(ctx, tab, "Enter"); err != nil {
				return err
			}
		} else {
			if err := b.call(ctx, tab, "Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": s, "text": s, "unmodifiedText": s}, nil); err != nil {
				return err
			}
			b.pause(ctx, 20, 70)
			if err := b.call(ctx, tab, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": s}, nil); err != nil {
				return err
			}
		}
		if ch == ' ' || b.between(0, 1) < 0.05 {
			b.pause(ctx, 150, 400) // between words, and now and then
		} else {
			b.pause(ctx, 40, 140)
		}
	}
	return nil
}

// wheel scrolls by dx, dy: in one event, or in wheel-notch steps when
// input is human.
func (b *Browser) wheel(ctx context.Context, tab *Tab, x, y, dx, dy float64) error {
	if !b.human.Load() {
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
