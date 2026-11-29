// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import "time"

// AgentPathChallenges (GET) detects the CAPTCHAs and bot challenges on the
// session's pages now and returns them as ChallengeList (docs/stealth.md).
const AgentPathChallenges = "/v1/challenges"

// Challenge vendors.
const (
	ChallengeCloudflare = "cloudflare"
	ChallengeRecaptcha  = "recaptcha"
	ChallengeHCaptcha   = "hcaptcha"
	ChallengeDataDome   = "datadome"
	ChallengePerimeterX = "perimeterx"
)

// Challenge kinds.
const (
	// ChallengeInterstitial is a page that stands in for the site until it
	// is passed (Cloudflare's "Just a moment", DataDome's, HUMAN's).
	ChallengeInterstitial = "interstitial"
	// ChallengeWidget is a checkbox or managed widget in the page
	// (Turnstile, reCAPTCHA v2, hCaptcha).
	ChallengeWidget = "widget"
	// ChallengePuzzle is an image or slider puzzle open over the page.
	ChallengePuzzle = "puzzle"
	// ChallengeInvisible is a widget with no visible part (reCAPTCHA v3).
	ChallengeInvisible = "invisible"
)

// Box is an element's rectangle in the page's viewport, in CSS pixels.
type Box struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Challenge is one CAPTCHA or bot challenge on one of the session's pages.
type Challenge struct {
	// ID is stable while the same challenge stays on the same page.
	ID       string `json:"id"`
	Vendor   string `json:"vendor"`
	Kind     string `json:"kind"`
	TargetID string `json:"targetId"`
	URL      string `json:"url"`
	// SiteKey is the widget's public site key, when it shows one.
	SiteKey string `json:"siteKey,omitempty"`
	// Box is where the challenge is on the page; nil when it has no
	// visible part.
	Box        *Box      `json:"box,omitempty"`
	DetectedAt time.Time `json:"detectedAt"`
	// Screenshot is a JPEG of the page when the challenge was detected,
	// base64; the list endpoints include it only when asked.
	Screenshot string `json:"screenshot,omitempty"`
}

// ChallengeList is the agent's answer to GET AgentPathChallenges.
type ChallengeList struct {
	Challenges []Challenge `json:"challenges"`
}

// ChallengeReport is what a stealth session's agent sends the control
// plane when challenges appear on or leave its pages.
type ChallengeReport struct {
	Detected []Challenge `json:"detected,omitempty"`
	Resolved []Challenge `json:"resolved,omitempty"`
}
