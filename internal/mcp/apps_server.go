// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The app tools for server sessions (see apps.go).

var errAppTODO = errors.New("the live view is not available here yet")

func (s *Server) livePoll(ctx context.Context, req *sdk.CallToolRequest, in livePollIn) (liveState, string, error) {
	return liveState{}, "", errAppTODO
}

func (s *Server) liveInput(ctx context.Context, req *sdk.CallToolRequest, in liveInputIn) (liveState, string, error) {
	return liveState{}, "", errAppTODO
}

func (s *Server) liveControl(ctx context.Context, req *sdk.CallToolRequest, in liveControlIn) (liveState, string, error) {
	return liveState{}, "", errAppTODO
}

func (s *Server) liveAnnotate(ctx context.Context, req *sdk.CallToolRequest, in liveAnnotateIn) (liveAnnotation, string, error) {
	return liveAnnotation{}, "", errAppTODO
}

func (s *Server) liveSessions(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	return liveSessions{}, "", errAppTODO
}

func (s *Server) liveWall(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	return liveSessions{}, "", errAppTODO
}
