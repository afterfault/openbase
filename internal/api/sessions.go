// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/resmap"
	"github.com/afterfault/openbase/internal/safeaction"
	"github.com/afterfault/openbase/internal/store"
)

type settings struct {
	ExtensionID                                                                 string
	Viewport                                                                    *struct{ Width, Height *int }
	BlockAds, SolveCaptchas, AdvancedStealth, Verified, IgnoreCertificateErrors bool
	RecordSession, LogSession, SoftwareWebGL                                    *bool
	Context, OS, RiskPolicyID, CaptchaImageSelector, CaptchaInputSelector       json.RawMessage
	AllowedDomains                                                              []string
	NavigationPolicy                                                            json.RawMessage

	// BlockResources is an OpenBase extension: resource types Chromium must not
	// load in this session (image, font, media, stylesheet). Off by default.
	BlockResources []string

	// Audio is an OpenBase extension: a virtual speaker and microphone
	// (docs/audio.md). Off by default.
	Audio bool

	// Camera is an OpenBase extension: a camera the session is fed images,
	// looping videos or streamed frames for (docs/camera.md). Off by default.
	Camera bool

	// Diet is an OpenBase extension: "off" (default), "agent" or "strict".
	// It lets the egress proxy refuse and cut bytes an agent does not need
	// (fonts, media, ads, large images), which needs TLS interception.
	Diet string

	// OpenBase observability extensions, all off by default: a resource map
	// to answer requests from (or record), per-phase wire timing, and the
	// stats timeline.
	ResourceMap *struct {
		ID, Mode string
		// KeepCredentials keeps cookies and Authorization headers in what
		// record mode captures; they are dropped by default.
		KeepCredentials bool
	}
	WireTiming    bool
	StatsTimeline bool

	// BotAuth signs the session's requests with Web Bot Auth (OpenBase
	// extension, off by default).
	BotAuth json.RawMessage
	// SafeActions is an OpenBase extension: hold state-changing requests
	// for a decision (docs/safe-actions.md). Off by default.
	SafeActions *contract.SafeActions

	// Stealth presents the session as the person's own Chrome
	// (docs/stealth.md): true or false, or absent for the project's
	// default. AdvancedStealth (Browserbase's name) true is the same as
	// Stealth true.
	Stealth *bool
	// Mode is "personal" (a person's own browsing: stealth by default) or
	// "automation"; absent, a session is personal when its context is.
	Mode string
	// HumanInput paces the MCP tools' typing, clicks and scrolls like a
	// person's. Absent, a stealth session's input is paced briskly and any
	// other's is sent at once; false sends it at once always.
	HumanInput *bool
	// Passkeys is an OpenBase extension: relay the pages' passkey requests
	// to the person in control, who answers them with their own
	// authenticator (docs/passkeys.md). Off by default.
	Passkeys bool
	// Privacy is an OpenBase extension: "standard" (the default) or
	// "strict". It can raise the project's setting, not lower it.
	Privacy string
}
type createRequest struct {
	ProjectID             *string
	ExtensionID           string
	BrowserSettings       settings
	Timeout               *int
	KeepAlive             bool
	Region                *string
	UserMetadata          json.RawMessage
	Labels                []string
	Proxies, RiskPolicyID json.RawMessage
	ProxySettings         struct{ CACertificates []string }
	// IdleTimeoutSec is an OpenBase extension: after that many seconds with
	// no client connection or CDP command the sandbox is frozen, and the next connection or
	// message thaws it. 0 or absent: never.
	IdleTimeoutSec *int
	// Egress is an OpenBase extension: egress.exit names the project's home
	// exit (openbase exit) that carries the session's web traffic.
	Egress *struct{ Exit string }
}

// params validates a create request. nav is the project's navigation
// policy and hold its minimum hold policy (normalized), each nil when it has
// none.
func (v createRequest) params(cfg config.Config, p store.Project, nav *contract.NavigationRules, hold *contract.SafeActionsMinimum) (store.CreateParams, error) {
	b := v.BrowserSettings
	in := store.CreateParams{ProjectID: p.ID, Region: cfg.Region, ExtensionID: v.ExtensionID, KeepAlive: v.KeepAlive, Metadata: v.UserMetadata, Labels: v.Labels, RecordSession: true, LogSession: true, SoftwareWebGL: cfg.SoftwareWebGL, Viewport: contract.DefaultViewport}
	if v.ProjectID != nil && *v.ProjectID != p.ID {
		return in, contract.ErrUnauthorized
	}
	for _, opt := range []struct {
		name string
		set  bool
	}{
		{"browserSettings.blockAds", b.BlockAds}, {"browserSettings.solveCaptchas", b.SolveCaptchas},
		{"browserSettings.verified", b.Verified}, {"browserSettings.os", b.OS != nil},
		{"browserSettings.riskPolicyId", b.RiskPolicyID != nil}, {"riskPolicyId", v.RiskPolicyID != nil},
		{"browserSettings.captchaImageSelector", b.CaptchaImageSelector != nil}, {"browserSettings.captchaInputSelector", b.CaptchaInputSelector != nil},
	} {
		if opt.set {
			return in, unsupported(opt.name)
		}
	}
	if len(v.Labels) > 1000 {
		return in, bad("labels accepts at most 1000 items")
	}
	labels, err := uniqueLabels(v.Labels)
	if err != nil {
		return in, err
	}
	in.Labels = labels
	if v.Timeout != nil {
		in.Timeout = *v.Timeout
		if in.Timeout < 60 || in.Timeout > 21600 {
			return in, bad("timeout must be between 60 and 21600 seconds")
		}
	}
	if v.IdleTimeoutSec != nil && *v.IdleTimeoutSec != 0 {
		if cfg.Runtime != config.RuntimeDocker {
			// Only the Docker runtime can freeze a sandbox.
			return in, unsupported("idleTimeoutSec on the " + cfg.Runtime + " runtime")
		}
		if *v.IdleTimeoutSec < 10 || *v.IdleTimeoutSec > 21600 {
			return in, bad("idleTimeoutSec must be 0 or between 10 and 21600 seconds")
		}
		in.IdleTimeoutSec = *v.IdleTimeoutSec
	}
	if v.Region != nil {
		in.Region = *v.Region
		if !config.IsRegion(in.Region) {
			return in, bad("invalid region")
		}
	}
	if b.Viewport != nil {
		if b.Viewport.Width != nil {
			in.Viewport.Width = *b.Viewport.Width
		}
		if b.Viewport.Height != nil {
			in.Viewport.Height = *b.Viewport.Height
		}
	}
	if in.Viewport.Width < 100 || in.Viewport.Width > 7680 || in.Viewport.Height < 100 || in.Viewport.Height > 4320 {
		return in, bad("browserSettings.viewport requires width 100..7680 and height 100..4320")
	}
	if v.UserMetadata != nil && v.UserMetadata[0] != '{' {
		return in, bad("userMetadata must be an object")
	}
	if b.ExtensionID != "" {
		if in.ExtensionID != "" && in.ExtensionID != b.ExtensionID {
			return in, bad("extensionId and browserSettings.extensionId disagree")
		}
		in.ExtensionID = b.ExtensionID
	}
	if err := stateParams(&in, b.Context, v.ProxySettings.CACertificates); err != nil {
		return in, err
	}
	navigation, err := navigationParams(nav, b.NavigationPolicy)
	if err != nil {
		return in, err
	}
	egress, err := egressParams(cfg, v.Proxies, b.AllowedDomains, b.IgnoreCertificateErrors, navigation, b.Diet)
	if err != nil {
		return in, err
	}
	if egress, err = exitParam(cfg, egress, v.Egress); err != nil {
		return in, err
	}
	if egress != nil {
		if in.Egress, err = sealEgress(cfg.SecretKey, egress); err != nil {
			return in, err
		}
	}
	if b.RecordSession != nil {
		in.RecordSession = *b.RecordSession
	}
	if b.LogSession != nil {
		in.LogSession = *b.LogSession
	}
	if b.SoftwareWebGL != nil {
		in.SoftwareWebGL = *b.SoftwareWebGL
	}
	if in.BlockResources, err = blockResources(b.BlockResources); err != nil {
		return in, err
	}
	in.Audio = b.Audio
	in.Camera = b.Camera
	if in.Observe, err = observeParams(b); err != nil {
		return in, err
	}
	if in.Observe.SafeActions, err = safeActionsParams(hold, b.SafeActions); err != nil {
		return in, err
	}
	if err := privacyParams(p, b.Privacy, &in); err != nil {
		return in, err
	}
	return in, nil
}

// safeActionsParams validates browserSettings.safeActions and layers it on
// the project's minimum hold policy (safeaction.Effective): a session can
// tighten the minimum, never loosen it. A setting the minimum does not allow
// is a 403.
func safeActionsParams(hold *contract.SafeActionsMinimum, raw *contract.SafeActions) (*contract.SafeActions, error) {
	if raw != nil && raw.Minimum != nil {
		return nil, bad("browserSettings.safeActions.minimum is the project's, set by the operator; a session cannot set it")
	}
	s, err := safeaction.Normalize(raw)
	if err != nil {
		return nil, bad(err.Error())
	}
	out, err := safeaction.Effective(hold, s)
	switch {
	case errors.Is(err, safeaction.ErrBelowMinimum):
		return nil, problem{http.StatusForbidden, err.Error()}
	case err != nil:
		return nil, bad(err.Error())
	}
	return out, nil
}

// observeParams validates the observability extensions.
func observeParams(b settings) (store.ObserveOptions, error) {
	o := store.ObserveOptions{WireTiming: b.WireTiming, Stats: b.StatsTimeline}
	if m := b.ResourceMap; m != nil {
		switch m.Mode {
		case resmap.ModeRecord:
			if m.ID != "" {
				return o, bad("browserSettings.resourceMap: record mode takes no id; it creates a new map")
			}
		case resmap.ModeStrict, resmap.ModePassthrough:
			if m.ID == "" {
				return o, bad("browserSettings.resourceMap.id is required in " + m.Mode + " mode")
			}
		default:
			return o, bad("browserSettings.resourceMap.mode must be record, strict or passthrough")
		}
		if m.KeepCredentials && m.Mode != resmap.ModeRecord {
			return o, bad("browserSettings.resourceMap.keepCredentials applies to record mode only")
		}
		o.ResourceMapID, o.ResourceMapMode, o.KeepCredentials = m.ID, m.Mode, m.KeepCredentials
	}
	return o, nil
}

// blockableResources are the resource types browserSettings.blockResources
// accepts, named as Chromium's declarativeNetRequest names them.
var blockableResources = []string{"image", "font", "media", "stylesheet"}

func blockResources(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(blockableResources))
	for _, want := range blockableResources {
		for _, got := range list {
			if got == want {
				out = append(out, want)
				break
			}
		}
	}
	for _, got := range list {
		if !slices.Contains(blockableResources, got) {
			return nil, bad("browserSettings.blockResources accepts only image, font, media and stylesheet")
		}
	}
	return out, nil
}

type sessionResponse struct {
	store.Session
	ConnectURL        string      `json:"connectUrl,omitempty"`
	SeleniumRemoteURL string      `json:"seleniumRemoteUrl,omitempty"`
	SigningKey        string      `json:"signingKey,omitempty"`
	Labels            *[]labelRef `json:"labels,omitempty"`
}

// labelRef is the label shape embedded in a session response.
type labelRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (a *API) response(r store.Session, original bool) sessionResponse {
	v := sessionResponse{Session: r}
	if r.Status == store.Running {
		public, connect := a.cfg.PublicURL, a.cfg.ConnectURL
		if original && r.PublicBase != "" && r.ConnectBase != "" {
			public, connect = r.PublicBase, r.ConnectBase
		}
		v.SigningKey = a.signer.SigningKey(r.ID)
		v.ConnectURL = connect + "/?" + url.Values{"signingKey": {v.SigningKey}}.Encode()
		v.SeleniumRemoteURL = public + "/webdriver"
	}
	return v
}
func (a *API) create(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v createRequest
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	if v.ProjectID != nil && *v.ProjectID != p.ID {
		return contract.ErrUnauthorized
	}
	key := r.Header.Get("Idempotency-Key")
	if key != "" {
		record, err := a.service.Replay(r.Context(), p.ID, key)
		if err == nil {
			write(w, 201, a.response(record, true))
			return nil
		}
		if !errors.Is(err, contract.ErrNotFound) {
			return err
		}
	}
	in, err := a.sessionParams(r.Context(), p, v)
	if err != nil {
		return err
	}
	in.IdempotencyKey = key
	in.CreatorKey = KeyID(r)
	record, err := a.service.Create(r.Context(), in)
	if err != nil {
		return err
	}
	serverTiming(w, r)
	write(w, 201, a.response(record, true))
	return nil
}
func (a *API) list(w http.ResponseWriter, r *http.Request, p store.Project) error {
	q := r.URL.Query()
	var matches []store.MetadataMatch
	if q.Has("q") {
		var err error
		if matches, err = parseMetadataQuery(q.Get("q")); err != nil {
			return err
		}
	}
	filter := q.Get("status")
	switch filter {
	case "", store.Pending, store.Running, store.Failed, store.Completed, store.TimedOut:
	default:
		return bad("invalid status filter")
	}
	list, err := a.db.Query(r.Context(), p.ID, filter, matches)
	if err != nil {
		return err
	}
	write(w, 200, list)
	return nil
}
func (a *API) get(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	v := a.response(record, false)
	if r.URL.Query().Has("includeLabels") {
		include, err := strconv.ParseBool(r.URL.Query().Get("includeLabels"))
		if err != nil {
			return bad("invalid includeLabels")
		}
		if include {
			labels, err := a.db.SessionLabels(r.Context(), record.ID)
			if err != nil {
				return err
			}
			refs := make([]labelRef, len(labels))
			for i, l := range labels {
				refs[i] = labelRef{l.ID, l.Name}
			}
			v.Labels = &refs
		}
	}
	write(w, 200, v)
	return nil
}
func (a *API) release(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct {
		ProjectID *string
		Status    string
	}
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if v.ProjectID != nil && *v.ProjectID != p.ID {
		return contract.ErrUnauthorized
	}
	if v.Status != "REQUEST_RELEASE" {
		return bad("status must be REQUEST_RELEASE")
	}
	record, err := a.service.Release(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, record)
	return nil
}

type debugPage struct {
	contract.PageTarget
	DebuggerURL           string `json:"debuggerUrl"`
	DebuggerFullscreenURL string `json:"debuggerFullscreenUrl"`
}

func (a *API) debug(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if record.Status != store.Running {
		return contract.ErrNotRunning
	}
	if r.URL.Query().Has("expiresIn") {
		return unsupported("expiresIn")
	}
	// access=view (an OpenBase extension) makes every link watch-only, in
	// the same response shape.
	control := true
	switch r.URL.Query().Get("access") {
	case "", "control":
	case "view":
		control = false
	default:
		return bad("access must be control or view")
	}
	info, err := a.service.Info(r.Context(), record)
	if err != nil {
		return err
	}
	links := a.response(record, false)
	// Signed links that open a view for liveLinkTTL: control links may
	// control the browser, view links only watch. None carries the signing
	// key. These are the links an app shows the person (Browserbase's live
	// view), so a control link acts as the person.
	scope := auth.LiveView
	if control {
		scope = auth.LivePerson
	}
	top := a.liveLink(record, scope, "")
	pages := make([]debugPage, 0, len(info.Pages))
	for _, target := range info.Pages {
		target.FaviconURL = favicon(target.URL, target.FaviconURL)
		page := a.liveLink(record, scope, target.ID)
		pages = append(pages, debugPage{target, page, page})
	}
	write(w, 200, map[string]any{"debuggerUrl": top, "debuggerFullscreenUrl": top, "wsUrl": links.ConnectURL, "pages": pages})
	return nil
}

// Chromium omits the icon on pages such as about:blank. Browserbase requires
// a URI even for those pages, so represent an absent icon as an empty data URI.
func favicon(page, icon string) string {
	u, err := url.Parse(icon)
	if icon != "" && err == nil {
		if u.IsAbs() {
			return u.String()
		}
		if base, err := url.Parse(page); err == nil && base.IsAbs() {
			return base.ResolveReference(u).String()
		}
	}
	return "data:,"
}
func (a *API) getLogs(w http.ResponseWriter, r *http.Request, p store.Project) error {
	entries, err := a.db.Logs(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, entries)
	return nil
}
func (a *API) extra(w http.ResponseWriter, r *http.Request, p store.Project) error {
	v, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	out := map[string]any{"id": v.ID, "status": v.Status, "failureReason": v.FailureReason, "failureDetail": v.FailureDetail, "endedAt": v.EndedAt, "startPath": v.StartPath}
	if v.CrashReportID != "" {
		out["crashReportId"] = v.CrashReportID
	}
	if v.Observe != (store.ObserveOptions{}) {
		out["observe"] = v.Observe
	}
	if v.BotAuth != nil {
		out["botAuth"] = v.BotAuth
	}
	if v.Audio {
		out["audio"] = true
	}
	if v.Camera {
		out["camera"] = true
	}
	write(w, 200, out)
	return nil
}
