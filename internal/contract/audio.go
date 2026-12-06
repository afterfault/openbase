// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
)

// Audio session endpoints of the agent (SessionConfig.Audio,
// docs/audio.md). Every stream is raw signed 16-bit little-endian mono PCM
// at the rate its rate query parameter names (AudioRates; AudioDefaultRate
// when absent).
const (
	// AgentPathAudio prefixes the audio endpoints.
	AgentPathAudio = "/v1/audio/"
	// AgentPathAudioSpeaker (GET, WebSocket) streams the speaker: binary
	// messages of 20 ms of PCM each.
	AgentPathAudioSpeaker = AgentPathAudio + "speaker"
	// AgentPathAudioMic (GET, WebSocket) plays the PCM of each binary
	// message the client sends into the microphone.
	AgentPathAudioMic = AgentPathAudio + "mic"
	// AgentPathAudioRecord (GET, seconds and rate) answers a WAV file of the
	// next seconds of the speaker.
	AgentPathAudioRecord = AgentPathAudio + "record"
	// AgentPathAudioPlay (POST, an audio file as the body, wait=true to
	// answer when it ends) plays the file into the microphone and answers
	// AudioPlayed.
	AgentPathAudioPlay = AgentPathAudio + "play"
)

// AgentCapabilityAudio is the capability of running SessionConfig.Audio.
const AgentCapabilityAudio = "audio"

// AudioRates are the sample rates the audio streams offer: 48000 is the
// speaker's own, 16000 and 8000 are what most speech-to-text services take.
var AudioRates = []int{8000, 16000, 24000, 48000}

// AudioDefaultRate is the rate of a stream that names none.
const AudioDefaultRate = 48000

// AudioRecordMaxSeconds caps one recording.
const AudioRecordMaxSeconds = 120

// ParseAudioRate reads a rate query parameter; "" is AudioDefaultRate.
func ParseAudioRate(s string) (int, error) {
	if s == "" {
		return AudioDefaultRate, nil
	}
	n, err := strconv.Atoi(s)
	if err == nil {
		for _, r := range AudioRates {
			if r == n {
				return n, nil
			}
		}
	}
	return 0, errors.New("rate must be 8000, 16000, 24000 or 48000")
}

// AudioPlayed answers AgentPathAudioPlay. Finished is set when the request
// waited for the end; DurationMS is then how long playback took.
type AudioPlayed struct {
	Finished   bool  `json:"finished"`
	DurationMS int64 `json:"durationMs,omitempty"`
}

// The duplex audio stream (AgentPathAudioStream, docs/audio.md "Duplex
// stream"): one WebSocket carries the speaker out and the microphone in.
const (
	// AgentPathAudioStream (GET, WebSocket; rate, frameMs, queueMs) sends
	// the speaker as AudioFrameHeader-prefixed frames and plays the PCM of
	// each binary message the client sends into the microphone.
	AgentPathAudioStream = AgentPathAudio + "stream"
	// AudioFrameHeader is the size of the header before each speaker
	// frame's PCM: sequence (uint32), dropped (uint32), capture time in
	// Unix microseconds (int64), all little-endian.
	AudioFrameHeader = 16
	// AudioDefaultFrameMS and AudioDefaultQueueMS are a stream's frame
	// length and slow-client queue when the request names none.
	AudioDefaultFrameMS = 20
	AudioDefaultQueueMS = 200
	// AudioMaxQueueMS caps queueMs.
	AudioMaxQueueMS = 2000
)

// AudioFrameMS are the frame lengths the duplex stream offers.
var AudioFrameMS = []int{10, 20}

// AudioStreamParams are the duplex stream's query parameters.
type AudioStreamParams struct {
	Rate, FrameMS, QueueMS int
}

// ParseAudioStream reads the duplex stream's query parameters; an absent
// one takes its default.
func ParseAudioStream(q url.Values) (AudioStreamParams, error) {
	rate, err := ParseAudioRate(q.Get("rate"))
	if err != nil {
		return AudioStreamParams{}, err
	}
	p := AudioStreamParams{Rate: rate, FrameMS: AudioDefaultFrameMS, QueueMS: AudioDefaultQueueMS}
	if s := q.Get("frameMs"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || !slices.Contains(AudioFrameMS, n) {
			return AudioStreamParams{}, errors.New("frameMs must be 10 or 20")
		}
		p.FrameMS = n
	}
	if s := q.Get("queueMs"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < p.FrameMS || n > AudioMaxQueueMS {
			return AudioStreamParams{}, fmt.Errorf("queueMs must be from frameMs (%d) to %d", p.FrameMS, AudioMaxQueueMS)
		}
		p.QueueMS = n
	}
	return p, nil
}

// Query is p as query parameters.
func (p AudioStreamParams) Query() url.Values {
	return url.Values{"rate": {strconv.Itoa(p.Rate)}, "frameMs": {strconv.Itoa(p.FrameMS)}, "queueMs": {strconv.Itoa(p.QueueMS)}}
}

// AudioStreamMessage is a text message on the duplex stream, either way.
// The server sends "format" first, then "pong" for each "ping"; the client
// sends "ping" and "clear" (drop microphone audio not yet played).
type AudioStreamMessage struct {
	Type string `json:"type"`
	// format: the stream's PCM and framing.
	Encoding     string `json:"encoding,omitempty"`
	Rate         int    `json:"rate,omitempty"`
	Channels     int    `json:"channels,omitempty"`
	FrameMS      int    `json:"frameMs,omitempty"`
	FrameSamples int    `json:"frameSamples,omitempty"`
	HeaderBytes  int    `json:"headerBytes,omitempty"`
	QueueMS      int    `json:"queueMs,omitempty"`
	// ping and pong: the client's id comes back with the server's clock.
	ID       json.RawMessage `json:"id,omitempty"`
	ServerUS int64           `json:"serverUs,omitempty"`
	// pong: how much microphone audio waits to play.
	MicQueuedMS int `json:"micQueuedMs,omitempty"`
}
