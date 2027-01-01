// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

const logBufferBytes = 8 << 20

type logBuffer struct {
	mu      sync.Mutex
	entries []contract.CDPLogEntry
	bytes   int
	dropped map[string]int64
	flush   chan struct{}
}

func newLogBuffer() *logBuffer {
	return &logBuffer{dropped: make(map[string]int64), flush: make(chan struct{}, 1)}
}

// AppendCDP takes ownership of a bounded copy. Disk writes never run on the gateway path.
func (s *Service) AppendCDP(e contract.CDPLogEntry) {
	b := s.logs
	size := len(e.RequestRaw) + len(e.RequestParams) + len(e.ResponseRaw) + len(e.ResponseResult) + len(e.Method) + len(e.FrameID) + len(e.LoaderID) + 128
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.entries) >= 1024 || size > logBufferBytes-b.bytes {
		b.dropped[e.SessionID]++
		return
	}
	e.RequestRaw = bytes.Clone(e.RequestRaw)
	e.RequestParams = bytes.Clone(e.RequestParams)
	e.ResponseRaw = bytes.Clone(e.ResponseRaw)
	e.ResponseResult = bytes.Clone(e.ResponseResult)
	b.bytes += size
	b.entries = append(b.entries, e)
	if len(b.entries) >= 64 {
		select {
		case b.flush <- struct{}{}:
		default:
		}
	}
}

type logHalf struct {
	Timestamp int64           `json:"timestamp,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Raw       string          `json:"rawBody"`
}
type wireLog struct {
	SessionID string   `json:"sessionId"`
	PageID    int      `json:"pageId"`
	Method    string   `json:"method"`
	FrameID   string   `json:"frameId,omitempty"`
	LoaderID  string   `json:"loaderId,omitempty"`
	Timestamp int64    `json:"timestamp,omitempty"`
	Request   *logHalf `json:"request,omitempty"`
	Response  *logHalf `json:"response,omitempty"`
}

func object(b []byte) json.RawMessage {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '{' && json.Valid(b) {
		return json.RawMessage(b)
	}
	return json.RawMessage("{}")
}

// CDP bodies may include the connect URL or bootstrap header of the caller.
var credential = regexp.MustCompile(`ob_(?:live|code|access|refresh)_[a-zA-Z0-9]{32}|[A-Za-z0-9_-]{48}\.[A-Za-z0-9_-]{43}`)

func (s *Service) wireLog(e contract.CDPLogEntry) (json.RawMessage, error) {
	r := wireLog{SessionID: e.SessionID, PageID: e.PageID, Method: e.Method, FrameID: e.FrameID, LoaderID: e.LoaderID}
	if !e.RequestAt.IsZero() {
		r.Timestamp = e.RequestAt.UnixMilli()
		r.Request = &logHalf{Timestamp: r.Timestamp, Params: object(e.RequestParams), Raw: string(e.RequestRaw)}
	}
	if !e.ResponseAt.IsZero() {
		t := e.ResponseAt.UnixMilli()
		if r.Timestamp == 0 {
			r.Timestamp = t
		}
		r.Response = &logHalf{Timestamp: t, Result: object(e.ResponseResult), Raw: string(e.ResponseRaw)}
	}
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	// Match the encoded value so quotes in a configured bootstrap key remain valid JSON.
	data = credential.ReplaceAllLiteral(data, []byte("[redacted]"))
	for _, secret := range []string{s.signer.AgentToken(e.SessionID), s.cfg.BootstrapKey} {
		if secret == "" {
			continue
		}
		escaped, _ := json.Marshal(secret)
		data = bytes.ReplaceAll(data, escaped[1:len(escaped)-1], []byte("[redacted]"))
	}
	if !json.Valid(data) {
		return nil, errors.New("log entry could not be redacted")
	}
	return data, nil
}

func (s *Service) flushLogs(ctx context.Context) {
	b := s.logs
	b.mu.Lock()
	entries, dropped := b.entries, b.dropped
	b.entries = nil
	b.bytes = 0
	b.dropped = make(map[string]int64)
	b.mu.Unlock()
	groups := make(map[string][]json.RawMessage)
	for _, e := range entries {
		raw, err := s.wireLog(e)
		if err != nil {
			dropped[e.SessionID]++
			continue
		}
		groups[e.SessionID] = append(groups[e.SessionID], raw)
	}
	for id := range groups {
		dropped[id] += 0
	}
	for id, n := range dropped {
		if err := s.db.AppendLogs(ctx, id, groups[id], n); err != nil {
			b.mu.Lock()
			b.dropped[id] += n + int64(len(groups[id]))
			b.mu.Unlock()
		}
	}
}
func (s *Service) writeLogs() {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 2*time.Second)
			s.flushLogs(ctx)
			cancel()
			return
		case <-s.logs.flush:
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		s.flushLogs(ctx)
		cancel()
	}
}

var _ contract.SessionDirectory = (*Service)(nil)
var _ contract.ConnectionObserver = (*Service)(nil)
var _ contract.LogSink = (*Service)(nil)
