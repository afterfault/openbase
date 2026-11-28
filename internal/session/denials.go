// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/telemetry"
)

// SandboxDeniedMethod is the session log entry for a refused system call,
// SandboxAuditedMethod for one an SCMP_ACT_LOG rule let run.
const (
	SandboxDeniedMethod  = "OpenBase.sandboxDenied"
	SandboxAuditedMethod = "OpenBase.sandboxAudited"
)

// watchDenials keeps the runtime's denial reader running while
// OPENBASE_SANDBOX_DEBUG is on. Every replica runs its own and logs the
// sessions it owns.
func (s *Service) watchDenials() {
	dl, ok := s.rt.(runtime.DenialLogger)
	if !ok {
		s.logger.Warn("OPENBASE_SANDBOX_DEBUG has no effect: this runtime cannot report sandbox denials (docs/sandbox-debugging.md)")
		return
	}
	for {
		err := dl.Denials(s.ctx, s.denied)
		if s.ctx.Err() != nil {
			return
		}
		if errors.Is(err, runtime.ErrUnsupported) {
			s.logger.Warn("OPENBASE_SANDBOX_DEBUG has no effect", "reason", err.Error())
			return
		}
		s.logger.Warn("sandbox denial reader stopped; restarting it", "error", errString(err))
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func errString(err error) string {
	if err == nil {
		return "exited"
	}
	return err.Error()
}

// denied logs a refused or audited call of a session this replica runs, in
// the control plane's log and the session's log (when
// browserSettings.logSession).
func (s *Service) denied(d runtime.Denial) {
	s.mu.Lock()
	l := s.live[d.SessionID]
	s.mu.Unlock()
	if l == nil {
		return
	}
	method, msg := SandboxDeniedMethod, "sandbox denied a system call"
	if d.Action == "log" {
		method, msg = SandboxAuditedMethod, "sandbox logged a system call"
	}
	s.logger.Info(msg, telemetry.LogSessionID, d.SessionID, "syscall", d.Syscall, "number", d.Number,
		"arch", d.Arch, "action", d.Action, "comm", d.Comm, "exe", d.Exe, "pid", d.PID)
	params, err := json.Marshal(struct {
		Syscall string `json:"syscall,omitempty"`
		Number  int    `json:"number"`
		Arch    string `json:"arch"`
		Action  string `json:"action"`
		Comm    string `json:"comm,omitempty"`
		Exe     string `json:"exe,omitempty"`
		PID     int    `json:"pid"`
	}{d.Syscall, d.Number, d.Arch, d.Action, d.Comm, d.Exe, d.PID})
	if err != nil {
		return
	}
	s.AppendCDP(contract.CDPLogEntry{SessionID: d.SessionID, Method: method, RequestAt: d.At, RequestParams: params, RequestRaw: params})
}
