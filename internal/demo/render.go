// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package demo

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// Renderer shows the steps of a run as they happen.
type Renderer interface {
	// Begin is called when a step starts, with the text for a running step.
	Begin(doing string)
	// End is called when the step finishes, passed or failed.
	End(s Step)
	// Done is called once, with the whole report, after the last step.
	Done(r *Report) error
}

// NewRenderer picks the renderer: JSON when asJSON, otherwise a live view
// that rewrites each line in place when tty is set, or one line per finished
// step when it is not. color adds green OK and red FAIL to the live view.
func NewRenderer(w io.Writer, asJSON, tty, color bool) Renderer {
	switch {
	case asJSON:
		return &jsonRenderer{w: w}
	case tty:
		return &lineRenderer{w: w, live: true, color: color}
	}
	return &lineRenderer{w: w}
}

type lineRenderer struct {
	w           io.Writer
	live, color bool
}

func (l *lineRenderer) Begin(doing string) {
	if l.live {
		_, _ = fmt.Fprintf(l.w, "[  ..  ] %s", doing)
	}
}

func (l *lineRenderer) End(s Step) {
	if l.live {
		_, _ = io.WriteString(l.w, "\r\x1b[2K")
	}
	_, _ = io.WriteString(l.w, Line(s, l.color)+"\n")
}

func (l *lineRenderer) Done(r *Report) error {
	_, err := io.WriteString(l.w, Summary(r)+"\n")
	return err
}

// Line is the finished line for one step.
func Line(s Step, color bool) string {
	tag, on := "[  OK  ]", "\x1b[32m"
	if !s.OK {
		tag, on = "[ FAIL ]", "\x1b[31m"
	}
	if color {
		tag = tag[:2] + on + tag[2:6] + "\x1b[0m" + tag[6:]
	}
	if !s.OK {
		return fmt.Sprintf("%s %s: %s (after %s)", tag, s.Title, s.Error, FormatDuration(s.Duration()))
	}
	return fmt.Sprintf("%s %s (%s)", tag, s.Title, FormatDuration(s.Duration()))
}

// Summary is the closing line.
func Summary(r *Report) string {
	if !r.OK {
		return fmt.Sprintf("Failed after %s.", FormatDuration(ms(r.TotalMS)))
	}
	return fmt.Sprintf("Browser ready in %s. All steps done in %s.", FormatDuration(ms(r.BrowserReadyMS)), FormatDuration(ms(r.TotalMS)))
}

// FormatDuration prints d the way a boot log does: 0.4 ms, 77 ms, 1.30 s.
func FormatDuration(d time.Duration) string {
	switch {
	case d < 10*time.Millisecond:
		return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Round(time.Millisecond)/time.Millisecond)
	}
	return fmt.Sprintf("%.2f s", d.Seconds())
}

func ms(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }

type jsonRenderer struct{ w io.Writer }

func (*jsonRenderer) Begin(string) {}
func (*jsonRenderer) End(Step)     {}
func (j *jsonRenderer) Done(r *Report) error {
	e := json.NewEncoder(j.w)
	e.SetIndent("", "  ")
	e.SetEscapeHTML(false)
	return e.Encode(r)
}

// secretQuery matches the value of a URL query parameter. Connect URLs carry
// signing tokens in their query, and dial errors can quote the URL.
var secretQuery = regexp.MustCompile(`([?&][^=?&\s"']*=)[^&\s"']*`)

// oneLine keeps an error message on one line for the log, with every URL
// query value replaced by REDACTED.
func oneLine(s string) string {
	return secretQuery.ReplaceAllString(strings.Join(strings.Fields(s), " "), "${1}REDACTED")
}
