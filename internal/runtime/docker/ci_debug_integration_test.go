// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package docker

// ci-debug only: timings of every request the test proxies pass to dockerd,
// and goroutine dumps of dockerd and containerd when one is slow.

import (
	"log"
	"net/http"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

type codeWriter struct {
	http.ResponseWriter
	code int
}

func (c *codeWriter) WriteHeader(code int) { c.code = code; c.ResponseWriter.WriteHeader(code) }
func (c *codeWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

var dumps atomic.Int32

func debugDump(name, why string) {
	if os.Getenv("OPENBASE_CI_DEBUG") == "" || dumps.Add(1) > 4 {
		return
	}
	out, err := exec.Command("sudo", "-n", "sh", "-c",
		"date -u +%T.%N; cat /proc/loadavg; for f in cpu io memory; do echo $f; cat /proc/pressure/$f; done; "+
			"grep -E 'MemAvailable|Dirty|Writeback:' /proc/meminfo; "+
			"ps -eo pid,stat,wchan:30,pcpu,rss,etimes,args --sort=-pcpu | head -25 | cut -c1-200; "+
			"echo D-state:; ps -eo pid,stat,wchan:30,args | awk '$2 ~ /D/' | cut -c1-200; "+
			"kill -USR1 $(pidof dockerd) $(pidof containerd); echo dumped").CombinedOutput()
	log.Printf("ci-debug %s: dump (%s): %v\n%s", name, why, err, out)
}

func timed(t *testing.T, h http.Handler) http.Handler {
	name := t.Name()
	start := time.Now()
	var n atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := n.Add(1)
		at := time.Since(start)
		done := make(chan struct{})
		go func() {
			select {
			case <-done:
			case <-time.After(8 * time.Second):
				debugDump(name, r.Method+" "+r.URL.Path+" outstanding 8s")
			}
		}()
		cw := &codeWriter{ResponseWriter: w, code: 200}
		h.ServeHTTP(cw, r)
		close(done)
		log.Printf("ci-debug %s: #%d %s %s at +%v: %d after %v", name, id, r.Method, r.URL.Path, at.Round(time.Millisecond), cw.code, (time.Since(start) - at).Round(time.Millisecond))
	})
}

func debugAnswer(name string, began time.Time, code int) {
	log.Printf("ci-debug %s: dockerd answered the held create %d after %v", name, code, time.Since(began).Round(time.Millisecond))
}
