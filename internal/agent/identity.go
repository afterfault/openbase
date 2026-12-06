// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
)

//go:embed identity.js
var identityJS string

// gpuProfile is the GPU a stealth session's WebGL reports: the
// WEBGL_debug_renderer_info strings, the limits that differ from the
// container's software renderer (by GL enum), and the extensions that GPU
// does not have.
type gpuProfile struct {
	Vendor         string         `json:"vendor"`
	Renderer       string         `json:"renderer"`
	WebGL          map[string]any `json:"webgl"`
	WebGL2         map[string]any `json:"webgl2"`
	HideExtensions []string       `json:"hideExtensions"`
}

// GL enums of the limits windowsGPU sets.
const (
	glMaxTextureSize                       = 0x0D33
	glMaxViewportDims                      = 0x0D3A
	glAliasedPointSizeRange                = 0x846D
	glMaxRenderbufferSize                  = 0x84E8
	glMaxCubeMapTextureSize                = 0x851C
	glMaxVertexAttribs                     = 0x8869
	glMaxTextureImageUnits                 = 0x8872
	glMaxVertexTextureImageUnits           = 0x8B4C
	glMaxCombinedTextureImageUnits         = 0x8B4D
	glMaxVertexUniformVectors              = 0x8DFB
	glMaxVaryingVectors                    = 0x8DFC
	glMaxFragmentUniformVectors            = 0x8DFD
	glMax3DTextureSize                     = 0x8073
	glMaxArrayTextureLayers                = 0x88FF
	glMaxFragmentUniformComponents         = 0x8B49
	glMaxVertexUniformComponents           = 0x8B4A
	glMaxVaryingComponents                 = 0x8B4B
	glMaxVertexUniformBlocks               = 0x8A2B
	glMaxFragmentUniformBlocks             = 0x8A2D
	glMaxCombinedUniformBlocks             = 0x8A2E
	glMaxUniformBufferBindings             = 0x8A2F
	glMaxCombinedVertexUniformComponents   = 0x8A31
	glMaxCombinedFragmentUniformComponents = 0x8A33
	glMaxVertexOutputComponents            = 0x9122
	glMaxFragmentInputComponents           = 0x9125
)

func glLimits(m map[int]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[strconv.Itoa(k)] = v
	}
	return out
}

// windowsGPU is an Intel UHD Graphics 620, the integrated GPU of a common
// Windows laptop, as Chrome on Windows reports it through ANGLE's Direct3D
// 11 backend: its renderer string and Direct3D 11's limits. The container
// renders with SwiftShader, whose name, limits and texture-compression
// extensions (ASTC and ETC, which Direct3D 11 does not expose) mark a
// server. The limits of WebGL 2 are consistent with WebGL 1's: 30 varying
// vectors are 120 components, and the combined uniform components are the
// uniform blocks' plus the default block's.
var windowsGPU = gpuProfile{
	Vendor:   "Google Inc. (Intel)",
	Renderer: "ANGLE (Intel, Intel(R) UHD Graphics 620 (0x00003EA0) Direct3D11 vs_5_0 ps_5_0, D3D11)",
	WebGL:    glLimits(webgl1Limits),
	WebGL2: glLimits(merge(webgl1Limits, map[int]any{
		glMax3DTextureSize:                     2048,
		glMaxArrayTextureLayers:                2048,
		glMaxFragmentUniformComponents:         4096,
		glMaxVertexUniformComponents:           16384,
		glMaxVaryingComponents:                 120,
		glMaxVertexOutputComponents:            120,
		glMaxFragmentInputComponents:           120,
		glMaxVertexUniformBlocks:               12,
		glMaxFragmentUniformBlocks:             12,
		glMaxCombinedUniformBlocks:             24,
		glMaxUniformBufferBindings:             24,
		glMaxCombinedVertexUniformComponents:   12*16384 + 16384,
		glMaxCombinedFragmentUniformComponents: 12*16384 + 4096,
	})),
	HideExtensions: []string{"WEBGL_compressed_texture_astc", "WEBGL_compressed_texture_etc", "WEBGL_compressed_texture_etc1"},
}

// webgl1Limits are the GPU's; the identity script reports the lower of
// each and the renderer's own, so a page never allocates past what the
// renderer supports (SwiftShader's sizes are 8192).
var webgl1Limits = map[int]any{
	glMaxTextureSize:               16384,
	glMaxCubeMapTextureSize:        16384,
	glMaxRenderbufferSize:          16384,
	glMaxViewportDims:              []int{32767, 32767},
	glAliasedPointSizeRange:        []float64{1, 1024},
	glMaxVertexAttribs:             16,
	glMaxVertexUniformVectors:      4096,
	glMaxFragmentUniformVectors:    1024,
	glMaxVaryingVectors:            30,
	glMaxTextureImageUnits:         16,
	glMaxVertexTextureImageUnits:   16,
	glMaxCombinedTextureImageUnits: 32,
}

func merge(a, b map[int]any) map[int]any {
	out := make(map[int]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// voice is one entry of speechSynthesis.getVoices().
type voice struct {
	VoiceURI     string `json:"voiceURI"`
	Name         string `json:"name"`
	Lang         string `json:"lang"`
	LocalService bool   `json:"localService"`
	Default      bool   `json:"default"`
}

// windowsVoices are the Windows desktop voices of a display language, by
// locale; Windows installs the voices of its own language.
var windowsVoices = map[string][]string{
	"en-US": {"Microsoft David - English (United States)", "Microsoft Mark - English (United States)", "Microsoft Zira - English (United States)"},
	"en-GB": {"Microsoft George - English (United Kingdom)", "Microsoft Hazel - English (United Kingdom)", "Microsoft Susan - English (United Kingdom)"},
	"en-IN": {"Microsoft Heera - English (India)", "Microsoft Ravi - English (India)"},
	"en-AU": {"Microsoft Catherine - English (Australia)", "Microsoft James - English (Australia)"},
	"en-CA": {"Microsoft Linda - English (Canada)", "Microsoft Richard - English (Canada)"},
	"de-DE": {"Microsoft Hedda - German (Germany)", "Microsoft Katja - German (Germany)", "Microsoft Stefan - German (Germany)"},
	"fr-FR": {"Microsoft Hortense - French (France)", "Microsoft Julie - French (France)", "Microsoft Paul - French (France)"},
	"es-ES": {"Microsoft Helena - Spanish (Spain)", "Microsoft Laura - Spanish (Spain)", "Microsoft Pablo - Spanish (Spain)"},
	"es-MX": {"Microsoft Raul - Spanish (Mexico)", "Microsoft Sabina - Spanish (Mexico)"},
	"it-IT": {"Microsoft Cosimo - Italian (Italy)", "Microsoft Elsa - Italian (Italy)"},
	"pt-BR": {"Microsoft Daniel - Portuguese (Brazil)", "Microsoft Maria - Portuguese (Brazil)"},
	"ja-JP": {"Microsoft Ayumi - Japanese (Japan)", "Microsoft Haruka - Japanese (Japan)", "Microsoft Ichiro - Japanese (Japan)"},
	"ko-KR": {"Microsoft Heami - Korean (Korean)"},
	"zh-CN": {"Microsoft Huihui - Chinese (Simplified, PRC)", "Microsoft Kangkang - Chinese (Simplified, PRC)", "Microsoft Yaoyao - Chinese (Simplified, PRC)"},
}

// googleVoices are the network voices Chrome lists on every desktop, in
// Chrome's order.
var googleVoices = [][2]string{
	{"Google Deutsch", "de-DE"}, {"Google US English", "en-US"}, {"Google UK English Female", "en-GB"},
	{"Google UK English Male", "en-GB"}, {"Google español", "es-ES"}, {"Google español de Estados Unidos", "es-US"},
	{"Google français", "fr-FR"}, {"Google हिन्दी", "hi-IN"}, {"Google Bahasa Indonesia", "id-ID"},
	{"Google italiano", "it-IT"}, {"Google 日本語", "ja-JP"}, {"Google 한국의", "ko-KR"},
	{"Google Nederlands", "nl-NL"}, {"Google polski", "pl-PL"}, {"Google português do Brasil", "pt-BR"},
	{"Google русский", "ru-RU"}, {"Google 普通话（中国大陆）", "zh-CN"}, {"Google 粤語（香港）", "zh-HK"},
	{"Google 國語（臺灣）", "zh-TW"},
}

// speechVoices are the voices Chrome on Windows lists for a person whose
// locale is locale: the Windows voices of that language (the English (United
// States) ones when it has none here), the first one the default, then
// Chrome's network voices.
func speechVoices(locale string) []voice {
	names, ok := windowsVoices[locale]
	if !ok {
		names = windowsVoices["en-US"]
		locale = "en-US"
	}
	var out []voice
	for i, n := range names {
		out = append(out, voice{VoiceURI: n, Name: n, Lang: locale, LocalService: true, Default: i == 0})
	}
	for _, g := range googleVoices {
		out = append(out, voice{VoiceURI: g[0], Name: g[0], Lang: g[1]})
	}
	return out
}

// desktopCores is the most logical processors a stealth session reports:
// the threads of the laptop CPUs that pair with windowsGPU. A host with
// fewer reports its own.
const desktopCores = 8

// identitySettings are the identity script's settings (identity.js).
type identitySettings struct {
	Tag      string      `json:"tag"`
	Platform string      `json:"platform"`
	GPU      *gpuProfile `json:"gpu,omitempty"`
	Voices   []voice     `json:"voices"`
	MaxCores int         `json:"maxCores"`
}

// identityScript is the script a stealth session runs in every frame and
// worker before their own scripts. Its source URL is a random name of this
// session, which the script removes from the stacks of errors its functions
// throw; no page can predict it.
func identityScript(locale string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	id := identitySettings{Tag: hex.EncodeToString(b[:]), Platform: windowsNavigatorPlatform, GPU: &windowsGPU, Voices: speechVoices(locale), MaxCores: desktopCores}
	cfg, _ := json.Marshal(id)
	var s strings.Builder
	s.WriteString("(")
	s.WriteString(identityJS)
	s.WriteString(")(")
	s.Write(cfg)
	s.WriteString(");\n//# sourceURL=")
	s.WriteString(id.Tag)
	s.WriteString("\n")
	return s.String()
}
