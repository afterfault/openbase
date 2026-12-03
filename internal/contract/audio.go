// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"errors"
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
