// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// webglPage keeps the GPU process busy every frame, as a heavy 3D page does.
const webglPage = `<!doctype html><title>webgl</title><style>html,body{margin:0;height:100%}canvas{width:100vw;height:100vh;display:block}</style><canvas id=c></canvas><script>const c=document.getElementById('c');c.width=innerWidth;c.height=innerHeight;const g=c.getContext('webgl');const s=(t,x)=>{const o=g.createShader(t);g.shaderSource(o,x);g.compileShader(o);return o};const p=g.createProgram();g.attachShader(p,s(g.VERTEX_SHADER,'attribute vec2 a;void main(){gl_Position=vec4(a,0,1);}'));g.attachShader(p,s(g.FRAGMENT_SHADER,'precision highp float;uniform float t;void main(){vec2 q=gl_FragCoord.xy/400.;float v=0.;for(int i=0;i<200;i++){v+=sin(q.x*float(i)+t)*cos(q.y*float(i)-t);}gl_FragColor=vec4(fract(v),.3,.6,1);}'));g.linkProgram(p);g.useProgram(p);const b=g.createBuffer();g.bindBuffer(g.ARRAY_BUFFER,b);g.bufferData(g.ARRAY_BUFFER,new Float32Array([-1,-1,3,-1,-1,3]),g.STATIC_DRAW);g.enableVertexAttribArray(0);g.vertexAttribPointer(0,2,g.FLOAT,false,0,0);const u=g.getUniformLocation(p,'t');(function f(n){g.uniform1f(u,n/1000);g.drawArrays(g.TRIANGLES,0,3);requestAnimationFrame(f)})(0);</script>`

// check_page on a page that renders WebGL every frame works from a cold
// start and from a claimed pooled browser alike.
func TestCheckPageWebGL(t *testing.T) {
	// Software WebGL at three viewports needs more than the test stack's
	// 384 MiB sessions; production sessions get 2 GiB.
	t.Setenv("OPENBASE_TEST_SESSION_MEMORY", envOr("OPENBASE_TEST_SESSION_MEMORY", "1g"))
	for _, pool := range []string{"0", "1"} {
		t.Run("warm pool "+pool, func(t *testing.T) {
			t.Setenv("OPENBASE_WARM_POOL_SIZE", pool)
			f := newStack(t)
			if pool != "0" {
				waitFor(t, "a ready pooled browser", 3*time.Minute, func() bool {
					conn, err := pgx.Connect(t.Context(), f.dsn)
					if err != nil {
						return false
					}
					defer conn.Close(context.Background()) //nolint:errcheck // test connection
					var n int
					_ = conn.QueryRow(t.Context(), "SELECT count(*) FROM warm_sandboxes WHERE state='ready'").Scan(&n)
					return n > 0
				})
			}
			a := connectHTTP(t, f, f.key)
			created, _ := a.call("session_create", map[string]any{})
			m := sessionPattern.FindStringSubmatch(created)
			if m == nil {
				t.Fatalf("no session in %s", created)
			}
			path := f.extraOf(t, f.key, m[1]).StartPath
			start := time.Now()
			report, images := a.call("check_page", map[string]any{"url": "data:text/html," + url.PathEscape(webglPage)})
			took := time.Since(start)
			t.Logf("start path %s; check_page took %s", path, took.Round(time.Millisecond))
			if want := map[string]string{"0": "cold", "1": "warm"}[pool]; path != want && (pool != "0" || path != "cold:pool_empty") {
				t.Errorf("start path %s, want %s", path, want)
			}
			if len(images) != 3 {
				t.Fatalf("check_page returned %d screenshots: %s", len(images), report)
			}
			// Software WebGL makes this page's cost follow host CPU load
			// (25 s idle, 90 s on a busy host); the bound is the tool's own.
			if took > 3*time.Minute {
				t.Errorf("check_page took %s on a WebGL page", took)
			}
			a.call("session_release", map[string]any{})
		})
	}
}
