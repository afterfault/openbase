// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Chromium commits its cookie database on a timer (about 30 s), so a kill
// loses the cookies set since the last commit. A persisting session's agent
// therefore reads the cookie jar over CDP every checkpointEvery and, when it
// changed, uploads it to the control plane, which keeps it beside the saved
// profile until the next clean save. The next launch restores the profile,
// then replaces its cookies with the checkpoint.
const (
	checkpointEvery = time.Second
	checkpointRetry = 5 * time.Second
	// cookieJarLimit bounds one checkpoint, both ways.
	cookieJarLimit = 4 << 20
)

// checkpointCookies runs until ctx ends or the profile is being exported.
func (st *state) checkpointCookies(ctx context.Context, endpoint string, ref *contract.Checkpoint) {
	target, err := st.controlURL(ref.CookiesURL)
	if err != nil {
		st.log.Error("cookie checkpoint URL refused; cookies are saved only at a clean end")
		return
	}
	t := time.NewTicker(checkpointEvery)
	defer t.Stop()
	var conn *websocket.Conn
	defer func() {
		if conn != nil {
			_ = conn.CloseNow()
		}
	}()
	var sent [32]byte
	var retryAt time.Time
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if st.exporting.Load() {
			return
		}
		if conn == nil {
			dial, cancel := context.WithTimeout(ctx, 3*time.Second)
			conn, err = wsrelay.Dial(dial, endpoint, "", nil)
			cancel()
			if err != nil {
				conn = nil
				continue
			}
			conn.SetReadLimit(wsrelay.ReadLimit)
		}
		jar, err := cookieJar(ctx, conn, n)
		if err != nil {
			_ = conn.CloseNow()
			conn = nil
			continue
		}
		sum := sha256.Sum256(jar)
		if sum == sent || time.Now().Before(retryAt) || st.exporting.Load() {
			continue
		}
		if err := st.putCookies(ctx, target, jar); err != nil {
			retryAt = time.Now().Add(checkpointRetry)
			st.log.Warn("cookie checkpoint not stored; will retry", "error", err.Error())
			continue
		}
		sent = sum
	}
}

// cookieJar reads every cookie of the browser's default context as the JSON
// list Storage.setCookies takes back.
func cookieJar(ctx context.Context, conn *websocket.Conn, id int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var res struct {
		Cookies []cdpCookie `json:"cookies"`
	}
	if err := call(ctx, conn, id, "Storage.getCookies", map[string]any{}, &res); err != nil {
		return nil, err
	}
	if res.Cookies == nil {
		res.Cookies = []cdpCookie{}
	}
	return json.Marshal(res.Cookies)
}

func (st *state) putCookies(ctx context.Context, target string, jar []byte) error {
	if len(jar) > cookieJarLimit {
		return errors.New("cookie jar exceeds the checkpoint limit")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(jar))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("control plane unreachable")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("control plane returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// restoreCookieJournal replaces the restored profile's cookies with the
// context's newer checkpoint.
func (st *state) restoreCookieJournal(ctx context.Context, endpoint, source string) error {
	target, err := st.controlURL(source)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("cookie checkpoint download failed")
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode == http.StatusNotFound {
		// Superseded by a clean save or replaced since launch: the profile
		// is the newest state.
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cookie checkpoint download returned HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, cookieJarLimit+1))
	if err != nil || len(b) > cookieJarLimit {
		return errors.New("cookie checkpoint unreadable or too large")
	}
	var list []cdpCookie
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New("invalid cookie checkpoint")
	}
	return setCookieJar(ctx, endpoint, list, true)
}

// setCookieJar writes cookies into the browser's default context, first
// removing every cookie it has when replace is set.
func setCookieJar(ctx context.Context, endpoint string, list []cdpCookie, replace bool) error {
	for i := range list {
		// A session cookie has no expiry: Storage.setCookies would read
		// getCookies' -1 as a date in the past.
		if list[i].Session || list[i].Expires <= 0 {
			list[i].Expires = 0
		}
		list[i].Session = false
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	defer conn.CloseNow() //nolint:errcheck // private connection
	if replace {
		if err := call(ctx, conn, 1, "Storage.clearCookies", map[string]any{}, nil); err != nil {
			return err
		}
	}
	if len(list) == 0 {
		return nil
	}
	return call(ctx, conn, 2, "Storage.setCookies", map[string]any{"cookies": list}, nil)
}
