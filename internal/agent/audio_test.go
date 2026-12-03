// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func TestWAVHeader(t *testing.T) {
	h := WAVHeader(16000, 32000)
	le := binary.LittleEndian
	if len(h) != 44 || !bytes.Equal(h[:4], []byte("RIFF")) || !bytes.Equal(h[8:16], []byte("WAVEfmt ")) || !bytes.Equal(h[36:40], []byte("data")) {
		t.Fatalf("header %q", h)
	}
	for _, c := range []struct {
		at   int
		got  uint32
		want uint32
	}{
		{4, le.Uint32(h[4:]), 36 + 32000},
		{16, le.Uint32(h[16:]), 16},
		{20, uint32(le.Uint16(h[20:])), 1},
		{22, uint32(le.Uint16(h[22:])), 1},
		{24, le.Uint32(h[24:]), 16000},
		{28, le.Uint32(h[28:]), 32000},
		{32, uint32(le.Uint16(h[32:])), 2},
		{34, uint32(le.Uint16(h[34:])), 16},
		{40, le.Uint32(h[40:]), 32000},
	} {
		if c.got != c.want {
			t.Errorf("byte %d: %d, want %d", c.at, c.got, c.want)
		}
	}
}

// A session started without audio answers every audio path with a clear
// error, and still advertises that its image can run audio.
func TestAudioOff(t *testing.T) {
	a := &api{auth: sha256.Sum256([]byte("Bearer tok")), started: make(chan struct{})}
	for _, path := range []string{contract.AgentPathAudioSpeaker, contract.AgentPathAudioMic, contract.AgentPathAudioRecord + "?seconds=1", contract.AgentPathAudioPlay} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "audio is off") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, healthRequest(""))
	if !contract.HasCapability(w.Header(), contract.AgentCapabilityAudio) {
		t.Fatalf("health headers %v", w.Header())
	}
}

func TestAudioStreamLimit(t *testing.T) {
	a := &audioServer{}
	var dones []func()
	for range audioSpeakerStreams {
		done, ok := a.open(&a.speakers, audioSpeakerStreams)
		if !ok {
			t.Fatal("a stream under the limit was refused")
		}
		dones = append(dones, done)
	}
	if _, ok := a.open(&a.speakers, audioSpeakerStreams); ok {
		t.Fatal("a stream over the limit was opened")
	}
	if !a.streaming() {
		t.Fatal("open streams do not count as activity")
	}
	for _, done := range dones {
		done()
	}
	if a.streaming() {
		t.Fatal("closed streams still count as activity")
	}
	if done, ok := a.open(&a.speakers, audioSpeakerStreams); !ok {
		t.Fatal("a freed slot was refused")
	} else {
		done()
	}
	var none *audioServer
	if none.streaming() {
		t.Fatal("no audio server counts as streaming")
	}
}

func TestAudioScript(t *testing.T) {
	s := audioScript("/tmp/x/native")
	for _, want := range []string{"module-native-protocol-unix", "socket=/tmp/x/native", "set-default-sink " + audioSpeaker, "set-default-source " + audioMic} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
}
