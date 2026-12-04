// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"errors"
	"net/url"
	"slices"
	"strings"
)

// Camera session endpoints of the agent (SessionConfig.Camera,
// docs/camera.md). The camera is a fixed CameraWidth x CameraHeight device;
// whatever it is fed is scaled to fit, centred on black.
const (
	// AgentPathCamera (PUT, an image or video file as the body) shows the
	// file on the camera and answers CameraShown; GET answers CameraShown
	// for what it shows now.
	AgentPathCamera = "/v1/camera"
	// AgentPathCameraFrames (GET, WebSocket) shows each JPEG or PNG image
	// the client sends as a binary message, until the next one.
	AgentPathCameraFrames = AgentPathCamera + "/frames"
	// AgentPathPermissions (POST, a PermissionGrant) grants a page origin
	// browser permissions; DELETE resets every grant.
	AgentPathPermissions = "/v1/permissions"
)

// AgentCapabilityCamera is the capability of running SessionConfig.Camera
// and AgentPathPermissions.
const AgentCapabilityCamera = "camera"

// The camera's format: 720p at 30 frames a second.
const (
	CameraWidth  = 1280
	CameraHeight = 720
	CameraFPS    = 30
)

// CameraFileLimit caps a file sent to AgentPathCamera.
const CameraFileLimit = 64 << 20

// CameraLoopFrames caps the frames of a looping video: about 90 MiB of
// frames at the camera's size, held in memory.
const CameraLoopFrames = 64

// CameraShown answers AgentPathCamera: what the camera shows.
type CameraShown struct {
	// Source is "default" (a dark frame), "image", "video" or "stream"
	// (frames sent over AgentPathCameraFrames).
	Source string `json:"source"`
	// Format is the file's format: png, jpeg, gif, y4m or mjpeg.
	Format string `json:"format,omitempty"`
	// Frames and FPS describe a looping video.
	Frames int     `json:"frames,omitempty"`
	FPS    float64 `json:"fps,omitempty"`
	Width  int     `json:"width"`
	Height int     `json:"height"`
}

// MediaPermissions are the permission names PermissionGrant accepts: the
// names of the Chrome DevTools Protocol's Browser.PermissionType that pages
// in a meeting ask for.
var MediaPermissions = []string{"audioCapture", "videoCapture", "notifications", "clipboardReadWrite", "clipboardSanitizedWrite", "geolocation"}

// permissionAliases are the names pages and people use for the same
// permissions (the Permissions API's camera and microphone).
var permissionAliases = map[string]string{"camera": "videoCapture", "microphone": "audioCapture", "mic": "audioCapture", "clipboard": "clipboardReadWrite"}

// PermissionGrant grants Origin's pages Permissions in the session's
// default browser context, or in BrowserContextID.
type PermissionGrant struct {
	Origin           string   `json:"origin"`
	Permissions      []string `json:"permissions"`
	BrowserContextID string   `json:"browserContextId,omitempty"`
}

// Normalize checks the grant and rewrites it to CDP's names: the origin as
// scheme://host[:port] and each permission as a Browser.PermissionType.
func (g PermissionGrant) Normalize() (PermissionGrant, error) {
	u, err := url.Parse(strings.TrimSpace(g.Origin))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return g, errors.New("origin must be an http or https origin such as https://meet.example.com")
	}
	out := PermissionGrant{Origin: u.Scheme + "://" + u.Host, BrowserContextID: g.BrowserContextID}
	if len(g.Permissions) == 0 {
		return g, errors.New("permissions must name at least one of camera, microphone, " + strings.Join(MediaPermissions, ", "))
	}
	for _, p := range g.Permissions {
		name := strings.TrimSpace(p)
		if alias, ok := permissionAliases[strings.ToLower(name)]; ok {
			name = alias
		}
		if !slices.Contains(MediaPermissions, name) {
			return g, errors.New("unknown permission " + p + ": use camera, microphone, " + strings.Join(MediaPermissions, ", "))
		}
		if !slices.Contains(out.Permissions, name) {
			out.Permissions = append(out.Permissions, name)
		}
	}
	return out, nil
}
