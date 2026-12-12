// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The app tools for local mode (see apps.go).

func (l *localSide) livePoll(ctx context.Context, req *sdk.CallToolRequest, in livePollIn) (liveState, string, error) {
	return liveState{}, "", errAppTODO
}

func (l *localSide) liveInput(ctx context.Context, req *sdk.CallToolRequest, in liveInputIn) (liveState, string, error) {
	return liveState{}, "", errAppTODO
}

func (l *localSide) liveControl(ctx context.Context, req *sdk.CallToolRequest, in liveControlIn) (liveState, string, error) {
	return liveState{}, "", errAppTODO
}

func (l *localSide) liveAnnotate(ctx context.Context, req *sdk.CallToolRequest, in liveAnnotateIn) (liveAnnotation, string, error) {
	return liveAnnotation{}, "", errAppTODO
}

func (l *localSide) liveSessions(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	return liveSessions{}, "", errAppTODO
}

func (l *localSide) liveWall(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	return liveSessions{}, "", errAppTODO
}
