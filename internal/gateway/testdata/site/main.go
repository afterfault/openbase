// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command site serves the integration fixtures on the disposable Docker network.
package main

import (
	"archive/zip"
	"bytes"
	"log"
	"net/http"
	"os"
	"time"
)

const page = `<!doctype html><meta charset="utf-8"><title>OpenBase fixture</title>
<style>*{margin:0}canvas{display:block}</style><canvas width="1280" height="3800"></canvas>
<script>
const canvas=document.querySelector("canvas"), ctx=canvas.getContext("2d");
const pixels=ctx.createImageData(canvas.width,canvas.height);
const words=new Uint32Array(pixels.data.buffer);
let seed=314159;
for(let i=0;i<words.length;i++){
  seed^=seed<<13;seed^=seed>>>17;seed^=seed<<5;
  words[i]=seed|0xff000000;
}
ctx.putImageData(pixels,0,0);
</script>`

func archive(files map[string]string) []byte {
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for name, body := range files {
		f, err := z.Create(name)
		if err != nil {
			panic(err)
		}
		if _, err = f.Write([]byte(body)); err != nil {
			panic(err)
		}
	}
	if err := z.Close(); err != nil {
		panic(err)
	}
	return out.Bytes()
}

func main() {
	token := os.Getenv("FIXTURE_TOKEN")
	valid := archive(map[string]string{
		"wrapped/manifest.json": `{"manifest_version":3,"name":"OpenBase test","version":"1.0","content_scripts":[{"matches":["http://*/*"],"js":["mark.js"],"run_at":"document_end"}]}`,
		"wrapped/mark.js":       `document.documentElement.dataset.extension="loaded"`,
	})
	invalid := archive(map[string]string{"../outside.txt": "invalid test entry"})
	second := archive(map[string]string{"manifest.json": `{"manifest_version":3,"name":"Second fixture","version":"1.0","content_scripts":[{"matches":["http://*/*"],"js":["second.js"]}]}`, "second.js": `document.documentElement.dataset.second="loaded"`})
	mux := http.NewServeMux()
	for p, b := range map[string][]byte{"/extension.zip": valid, "/second.zip": second, "/unsafe.zip": invalid} {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			if token == "" || r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "unauthorized", 401)
				return
			}
			_, _ = w.Write(b)
		})
	}
	mux.HandleFunc("/page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	})
	log.Fatal((&http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe())
}
