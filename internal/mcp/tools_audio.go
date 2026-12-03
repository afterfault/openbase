// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/store"
)

type audioRecordIn struct {
	SessionID  string  `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	Seconds    float64 `json:"seconds,omitempty" jsonschema:"how long to record, up to 120 seconds (default 5)"`
	SampleRate int     `json:"sampleRate,omitempty" jsonschema:"8000, 16000, 24000 or 48000 (default 48000); most speech-to-text services take 16000"`
}

type audioPlayIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	URL       string `json:"url,omitempty" jsonschema:"http or https URL of a WAV, MP3, FLAC or Ogg file (at most 32 MiB)"`
	Base64    string `json:"base64,omitempty" jsonschema:"the audio file's bytes as base64, instead of url"`
	Wait      *bool  `json:"wait,omitempty" jsonschema:"return when playback ends (default true); false returns once it starts"`
}

// audioFileLimit caps a file audio_play plays, as the agent does.
const audioFileLimit = 32 << 20

func (s *Server) audioTools() {
	add(s, &sdk.Tool{Name: "audio_record", Description: "Record what the session's speaker plays (pages, calls, videos) for a few seconds and save it as a WAV file (16-bit mono PCM). Returns a download link and the level. Needs a session created with audio true.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in audioRecordIn) (result, error) {
			r, err := k.audioSession(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			seconds := cmp.Or(in.Seconds, 5)
			if seconds <= 0 || seconds > contract.AudioRecordMaxSeconds {
				return result{}, fmt.Errorf("seconds must be more than 0 and at most %d", contract.AudioRecordMaxSeconds)
			}
			rate, err := contract.ParseAudioRate(rateText(in.SampleRate))
			if err != nil {
				return result{}, errors.New("sampleRate must be 8000, 16000, 24000 or 48000")
			}
			q := url.Values{"seconds": {strconv.FormatFloat(seconds, 'f', -1, 64)}, "rate": {strconv.Itoa(rate)}}
			wav, err := s.audioCall(ctx, r, http.MethodGet, contract.AgentPathAudioRecord, q, nil)
			if err != nil {
				return result{}, err
			}
			name := "speaker-" + time.Now().UTC().Format("20060102T150405Z") + ".wav"
			a, err := s.saveArtifact(ctx, k.c.project.ID, r.ID, "audio", name, "audio/wav", bytes.NewReader(wav))
			if err != nil {
				return result{}, err
			}
			text := fmt.Sprintf("recorded %.1f s of session %s's speaker: %s, %d Hz, 16-bit mono, %d KB\n%s\nlevel: %s",
				seconds, r.ID, name, rate, len(wav)/1024, s.d.API.ArtifactURL(a.ID)+"&download=1", audioLevel(wav))
			return result{text: text}, nil
		})

	add(s, &sdk.Tool{Name: "audio_play", Description: "Play an audio file (WAV, MP3, FLAC or Ogg, from a URL or base64) into the session's microphone, so a page that listens (a web call, a voice app) hears it. Waits until it ends unless wait is false. Needs a session created with audio true."},
		func(ctx context.Context, k *call, in audioPlayIn) (result, error) {
			if (in.URL == "") == (in.Base64 == "") {
				return result{}, errors.New("pass url or base64, not both")
			}
			r, err := k.audioSession(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			var data []byte
			if in.URL != "" {
				if data, err = s.fetchAudio(ctx, in.URL); err != nil {
					return result{}, err
				}
			} else if data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(in.Base64)); err != nil {
				return result{}, errors.New("base64 is not valid standard base64")
			}
			if len(data) == 0 || len(data) > audioFileLimit {
				return result{}, errors.New("the audio file must be 1 byte to 32 MiB")
			}
			wait := in.Wait == nil || *in.Wait
			body, err := s.audioCall(ctx, r, http.MethodPost, contract.AgentPathAudioPlay, url.Values{"wait": {strconv.FormatBool(wait)}}, bytes.NewReader(data))
			if err != nil {
				return result{}, err
			}
			var played contract.AudioPlayed
			_ = json.Unmarshal(body, &played)
			if !played.Finished {
				return result{text: fmt.Sprintf("playing into session %s's microphone; it continues in the background", r.ID)}, nil
			}
			return result{text: fmt.Sprintf("played %.1f s into session %s's microphone", float64(played.DurationMS)/1000, r.ID)}, nil
		})
}

func rateText(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// audioSession is the call's session when it has audio.
func (k *call) audioSession(ctx context.Context, id string) (store.Session, error) {
	r, err := k.sessionID(ctx, id)
	if err != nil {
		return r, err
	}
	if !r.Audio {
		return r, fmt.Errorf("session %s has no audio: start one with session_create audio true", r.ID)
	}
	return r, nil
}

// audioCall makes an audio request of the session's agent and returns the
// answer's body, or the agent's message as the error.
func (s *Server) audioCall(ctx context.Context, r store.Session, method, path string, q url.Values, body io.Reader) ([]byte, error) {
	resp, err := s.d.Sessions.Audio(ctx, r, method, path, q, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Message string }
		if json.Unmarshal(out, &e) == nil && e.Message != "" {
			return nil, errors.New(e.Message)
		}
		return nil, fmt.Errorf("the session's audio answered HTTP %d", resp.StatusCode)
	}
	return out, nil
}

// fetchAudio downloads an audio file the way server-side fetches do: only
// to public addresses (and OPENBASE_EGRESS_ALLOW), at most audioFileLimit.
func (s *Server) fetchAudio(ctx context.Context, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("url must be an http or https URL")
	}
	guard, err := netguard.New(s.d.Config.EgressAllow)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{DialContext: guard.DialContext, Proxy: nil}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req) // #nosec G704 -- every address is checked by netguard, redirects included.
	if err != nil {
		if errors.Is(err, netguard.ErrDenied) {
			return nil, errors.New("the url's address may not be fetched from the server (private or local)")
		}
		return nil, fmt.Errorf("could not download the audio file: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not download the audio file: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, audioFileLimit+1))
	if err != nil {
		return nil, fmt.Errorf("could not download the audio file: %w", err)
	}
	return data, nil
}

// audioLevel describes a 16-bit WAV's peak and RMS level in dBFS.
func audioLevel(wav []byte) string {
	if len(wav) <= 44 {
		return "silent"
	}
	pcm := wav[44:]
	var peak, sum float64
	n := len(pcm) / 2
	for i := range n {
		v := math.Abs(float64(int16(binary.LittleEndian.Uint16(pcm[2*i:])))) / 32768 // #nosec G115 -- a sample's bits
		peak = max(peak, v)
		sum += v * v
	}
	if peak == 0 {
		return "silent (every sample is zero)"
	}
	db := func(v float64) float64 { return 20 * math.Log10(v) }
	return fmt.Sprintf("peak %.1f dBFS, RMS %.1f dBFS", db(peak), db(math.Sqrt(sum/float64(n))))
}
