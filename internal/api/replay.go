// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"crypto/hmac"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

func (a *API) replayRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/sessions/{id}/replays":              a.replays,
		"GET /v1/sessions/{id}/replays/{pageId}":     a.replayPlaylist,
		"POST /v1/sessions/{id}/recording/downloads": a.requestRecordingDownloads,
		"GET /v1/sessions/{id}/recording/downloads":  a.recordingDownloads,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	m.HandleFunc("GET /v1/sessions/{id}/replays/{pageId}/segments/{n}", a.replaySegment)
	m.HandleFunc("GET /v1/sessions/{id}/recording/downloads/{file}", a.recordingFile)
}

// replayToken lets HLS players and download links fetch media without an API key.
func (a *API) replayToken(id string) string { return a.signer.ReplayToken(id) }

func (a *API) replays(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, err := a.db.ReplayPages(r.Context(), record.ID)
	if err != nil {
		return err
	}
	pages := make([]map[string]any, 0, len(list))
	for _, rp := range list {
		pages = append(pages, map[string]any{"pageId": strconv.Itoa(rp.Index), "url": rp.URL, "startTimeMs": rp.StartMs, "endTimeMs": rp.EndMs})
	}
	write(w, 200, map[string]any{"pages": pages, "pageCount": len(pages)})
	return nil
}

func (a *API) replayPage(r *http.Request, session string) (store.ReplayPage, error) {
	idx, err := strconv.Atoi(r.PathValue("pageId"))
	if err != nil || idx < 0 || idx > 999 {
		return store.ReplayPage{}, contract.ErrNotFound
	}
	list, err := a.db.ReplayPages(r.Context(), session)
	if err != nil {
		return store.ReplayPage{}, err
	}
	for _, rp := range list {
		if rp.Index == idx {
			return rp, nil
		}
	}
	return store.ReplayPage{}, contract.ErrNotFound
}

// replayPlaylist returns the page's HLS VOD playlist with absolute, signed
// segment URLs.
func (a *API) replayPlaylist(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	rp, err := a.replayPage(r, record.ID)
	if err != nil {
		return err
	}
	base := fmt.Sprintf("%s/v1/sessions/%s/replays/%d/segments/", a.cfg.PublicURL, record.ID, rp.Index)
	token := a.replayToken(record.ID)
	var b strings.Builder
	n := 0
	for _, line := range strings.Split(strings.TrimRight(rp.Playlist, "\n"), "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), ".ts") && !strings.HasPrefix(line, "#") {
			line = fmt.Sprintf("%s%d?token=%s", base, n, token)
			n++
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	_, err = io.WriteString(w, b.String())
	return err
}

// media authenticates a token-signed media request and returns its session.
func (a *API) media(r *http.Request) (store.Session, error) {
	// Links stop working once the project's deletion starts.
	record, err := a.db.LookupUndeleted(r.Context(), r.PathValue("id"))
	if err != nil {
		return record, err
	}
	if !hmac.Equal([]byte(a.replayToken(record.ID)), []byte(r.URL.Query().Get("token"))) {
		return record, contract.ErrUnauthorized
	}
	return record, nil
}

func (a *API) serveBlob(w http.ResponseWriter, r *http.Request, id, contentType string) {
	f, err := a.blobs.Open(r.Context(), id)
	if err != nil {
		fail(w, contract.ErrNotFound)
		return
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", zeroTime, rs)
		return
	}
	_, _ = io.Copy(w, f)
}

func (a *API) replaySegment(w http.ResponseWriter, r *http.Request) {
	record, err := a.media(r)
	if err != nil {
		fail(w, err)
		return
	}
	rp, err := a.replayPage(r, record.ID)
	n, convErr := strconv.Atoi(r.PathValue("n"))
	if err != nil || convErr != nil || n < 0 || n >= len(rp.Segments) {
		fail(w, contract.ErrNotFound)
		return
	}
	a.serveBlob(w, r, rp.Segments[n], "video/mp2t")
}

func (a *API) downloadsBody(r *http.Request, record store.Session) (map[string]any, error) {
	list, err := a.db.ReplayPages(r.Context(), record.ID)
	if err != nil {
		return nil, err
	}
	downloads := make([]map[string]any, 0, len(list))
	for _, rp := range list {
		d := map[string]any{"pageId": strconv.Itoa(rp.Index), "status": rp.MP4Status}
		if rp.MP4Status == "COMPLETED" {
			d["downloadUrl"] = fmt.Sprintf("%s/v1/sessions/%s/recording/downloads/%d.mp4?token=%s", a.cfg.PublicURL, record.ID, rp.Index, a.replayToken(record.ID))
			d["completedAt"] = rp.MP4CompletedAt
		}
		downloads = append(downloads, d)
	}
	return map[string]any{"downloads": downloads}, nil
}

func (a *API) requestRecordingDownloads(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	switch {
	case record.Live():
		return problem{http.StatusConflict, "the session is still running; request downloads after it ends"}
	case !record.RecordSession:
		return problem{http.StatusUnprocessableEntity, "the session was not recorded (browserSettings.recordSession was false)"}
	}
	if err := a.db.RequestMP4(r.Context(), record.ID); err != nil {
		return err
	}
	a.service.NudgeReplays()
	body, err := a.downloadsBody(r, record)
	if err != nil {
		return err
	}
	write(w, http.StatusAccepted, body)
	return nil
}

func (a *API) recordingDownloads(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	body, err := a.downloadsBody(r, record)
	if err != nil {
		return err
	}
	write(w, 200, body)
	return nil
}

func (a *API) recordingFile(w http.ResponseWriter, r *http.Request) {
	record, err := a.media(r)
	if err != nil {
		fail(w, err)
		return
	}
	page, ok := strings.CutSuffix(r.PathValue("file"), ".mp4")
	if !ok {
		fail(w, contract.ErrNotFound)
		return
	}
	r.SetPathValue("pageId", page)
	rp, err := a.replayPage(r, record.ID)
	if err != nil || rp.MP4Status != "COMPLETED" || rp.MP4Blob == "" {
		fail(w, contract.ErrNotFound)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fmt.Sprintf("%s-page-%d.mp4", record.ID, rp.Index)))
	a.serveBlob(w, r, rp.MP4Blob, "video/mp4")
}

var zeroTime time.Time
