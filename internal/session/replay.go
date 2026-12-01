// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/safefile"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/store"
)

// frame is one screencast frame uploaded by the agent.
type frame struct {
	TargetID string  `json:"targetId"`
	URL      string  `json:"url"`
	TS       float64 `json:"ts"`
	Data     string  `json:"data"`
}

type framePage struct {
	target, url string
	dir         string
	stamps      []float64
}

// nudgeReplays wakes the render worker.
func (s *Service) nudgeReplays() {
	select {
	case s.renders <- struct{}{}:
	default:
	}
}

// renderReplays renders queued replays and requested MP4s one at a time.
// renderReplays runs on the leader only: ResetReplays requeues every
// interrupted render, which is safe only with one renderer.
func (s *Service) renderReplays(ctx context.Context) {
	if err := s.db.ResetReplays(ctx); err != nil && ctx.Err() == nil {
		s.logger.Warn("could not requeue interrupted replays")
	}
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		for ctx.Err() == nil {
			if !s.renderNext() {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.renders:
		}
	}
}

// renderNext does one unit of work and reports whether there may be more.
func (s *Service) renderNext() bool {
	id, err := s.db.ClaimReplay(s.ctx)
	if err != nil {
		return false
	}
	if id != "" {
		ctx, cancel := context.WithTimeout(s.ctx, 30*time.Minute)
		defer cancel()
		if err := s.renderReplay(ctx, id); err != nil {
			s.logger.Warn("recording render failed", "session_id", id, "error", err.Error())
			if s.ctx.Err() == nil {
				_ = s.db.FailReplay(s.ctx, id)
			}
		}
		return true
	}
	p, ok, err := s.db.NextMP4(s.ctx)
	if err != nil || !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Minute)
	defer cancel()
	blob, err := s.renderMP4(ctx, p)
	if err != nil {
		s.logger.Warn("MP4 render failed", "session_id", p.SessionID, "page", p.Index, "error", err.Error())
	}
	if s.ctx.Err() == nil {
		s.finishMP4(p, blob)
	}
	return true
}

// finishMP4 records a page's MP4 render. When the record fails, the page is
// gone (its project was deleted, or retention removed it), nothing names the
// uploaded MP4, so it is removed.
func (s *Service) finishMP4(p store.ReplayPage, blob string) {
	err := s.db.FinishMP4(s.ctx, p.SessionID, p.Index, blob)
	if err == nil || blob == "" {
		return
	}
	if rmErr := s.blobs.Remove(context.WithoutCancel(s.ctx), blob); rmErr != nil {
		s.logger.Warn("MP4 of a removed recording page not removed", "session_id", p.SessionID, "page", p.Index, "error", rmErr.Error())
	}
}

// renderReplay turns a session's screencast frames into one HLS stream per page.
func (s *Service) renderReplay(ctx context.Context, id string) error {
	work, err := os.MkdirTemp("", "openbase-replay-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	rec, err := s.db.Lookup(ctx, id)
	if err != nil {
		return err
	}
	ctx = keys.ForProject(ctx, rec.ProjectID)
	pages, err := s.collectFrames(ctx, id, work)
	if err != nil {
		return err
	}
	var out []store.ReplayPage
	for i, p := range pages {
		if len(p.stamps) == 0 {
			continue
		}
		rp, err := s.encodePage(ctx, p)
		if err != nil {
			s.removeBlobs(ctx, out)
			return err
		}
		rp.Index, rp.TargetID, rp.URL = i, p.target, p.url
		rp.StartMs, rp.EndMs = int64(p.stamps[0]), int64(p.stamps[len(p.stamps)-1])
		out = append(out, rp)
	}
	frames, err := s.db.SaveReplay(ctx, id, out)
	if err != nil {
		s.removeBlobs(ctx, out)
		return err
	}
	for _, b := range frames {
		_ = s.blobs.Remove(ctx, b)
	}
	s.emit(rec.ProjectID, "recording.ready", map[string]any{"sessionId": id, "pages": len(out)})
	return nil
}

func (s *Service) removeBlobs(ctx context.Context, pages []store.ReplayPage) {
	ctx = context.WithoutCancel(ctx)
	for _, p := range pages {
		for _, b := range p.Segments {
			_ = s.blobs.Remove(ctx, b)
		}
	}
}

// collectFrames writes every frame to a per-page directory, pages numbered in
// the order they first appear.
func (s *Service) collectFrames(ctx context.Context, id, work string) ([]*framePage, error) {
	chunks, err := s.db.ObserveChunks(ctx, id, "frames")
	if err != nil {
		return nil, err
	}
	var pages []*framePage
	byTarget := map[string]*framePage{}
	for _, c := range chunks {
		f, err := s.blobs.Open(ctx, c)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
		for sc.Scan() {
			var fr frame
			if json.Unmarshal(sc.Bytes(), &fr) != nil || fr.TargetID == "" || fr.TS <= 0 {
				continue
			}
			img, err := base64.StdEncoding.DecodeString(fr.Data)
			if err != nil || len(img) == 0 {
				continue
			}
			p := byTarget[fr.TargetID]
			if p == nil {
				if len(pages) >= 1000 {
					continue
				}
				p = &framePage{target: fr.TargetID, dir: filepath.Join(work, fmt.Sprint(len(pages)))}
				if err := os.Mkdir(p.dir, 0o700); err != nil {
					_ = f.Close()
					return nil, err
				}
				byTarget[fr.TargetID] = p
				pages = append(pages, p)
			}
			if n := len(p.stamps); n > 0 && fr.TS <= p.stamps[n-1] {
				continue // Out of order or duplicate.
			}
			if fr.URL != "" {
				p.url = fr.URL
			}
			if err := safefile.Create(filepath.Join(p.dir, fmt.Sprintf("f%06d.jpg", len(p.stamps))), img, 0o600); err != nil {
				_ = f.Close()
				return nil, err
			}
			p.stamps = append(p.stamps, fr.TS)
		}
		_ = f.Close()
	}
	return pages, nil
}

// concatList is an ffconcat script that shows each frame until the next one.
// The last frame is held for a second.
func concatList(stamps []float64) string {
	var b strings.Builder
	b.WriteString("ffconcat version 1.0\n")
	for i := range stamps {
		d := 1.0
		if i+1 < len(stamps) {
			d = (stamps[i+1] - stamps[i]) / 1000
		}
		fmt.Fprintf(&b, "file f%06d.jpg\nduration %.3f\n", i, max(d, 0.001))
	}
	// ffconcat applies the last duration only when the file repeats.
	fmt.Fprintf(&b, "file f%06d.jpg\n", len(stamps)-1)
	return b.String()
}

var segmentLine = regexp.MustCompile(`^seg(\d{4})\.ts$`)

func (s *Service) ffmpeg(ctx context.Context, dir string, args ...string) error {
	prog, err := safeexec.OptIn(s.cfg.FFmpeg, "OPENBASE_FFMPEG")
	if err != nil {
		return err
	}
	cmd := prog.Command(ctx, append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y"}, args...)...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("ffmpeg: %w: %s", err, msg)
	}
	return nil
}

// encodePage encodes one page's frames to 10 fps H.264 HLS and stores the
// segments. The playlist keeps local segment names; the API rewrites them.
func (s *Service) encodePage(ctx context.Context, p *framePage) (store.ReplayPage, error) {
	var rp store.ReplayPage
	if err := safefile.WriteAtomic(filepath.Join(p.dir, "list.txt"), []byte(concatList(p.stamps)), 0o600); err != nil {
		return rp, err
	}
	err := s.ffmpeg(ctx, p.dir, "-f", "concat", "-safe", "0", "-i", "list.txt",
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2,format=yuv420p", "-r", "10",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "32", "-g", "60",
		"-f", "hls", "-hls_time", "6", "-hls_playlist_type", "vod", "-hls_segment_filename", "seg%04d.ts", "index.m3u8")
	if err != nil {
		return rp, err
	}
	playlist, err := os.ReadFile(filepath.Join(p.dir, "index.m3u8"))
	if err != nil {
		return rp, err
	}
	rp.Playlist = string(playlist)
	for _, line := range strings.Split(rp.Playlist, "\n") {
		if !segmentLine.MatchString(strings.TrimSpace(line)) {
			continue
		}
		seg, err := os.Open(filepath.Join(p.dir, strings.TrimSpace(line))) // #nosec G304 G703 -- segmentLine allows only segNNNN.ts in our temp dir
		if err != nil {
			return rp, err
		}
		id := uuid.NewString()
		err = s.blobs.Put(ctx, id, seg)
		_ = seg.Close()
		if err != nil {
			return rp, err
		}
		rp.Segments = append(rp.Segments, id)
	}
	if len(rp.Segments) == 0 {
		return rp, errors.New("ffmpeg produced no segments")
	}
	return rp, nil
}

// renderMP4 remuxes a page's HLS segments into one MP4 blob.
func (s *Service) renderMP4(ctx context.Context, p store.ReplayPage) (string, error) {
	work, err := os.MkdirTemp("", "openbase-mp4-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(work) }()
	for i, b := range p.Segments {
		if err := s.copyBlob(ctx, b, filepath.Join(work, fmt.Sprintf("seg%04d.ts", i))); err != nil {
			return "", err
		}
	}
	if err := safefile.WriteAtomic(filepath.Join(work, "index.m3u8"), []byte(p.Playlist), 0o600); err != nil {
		return "", err
	}
	if err := s.ffmpeg(ctx, work, "-allowed_extensions", "ALL", "-i", "index.m3u8", "-c", "copy", "-movflags", "+faststart", "out.mp4"); err != nil {
		return "", err
	}
	f, err := os.Open(filepath.Join(work, "out.mp4")) // #nosec G304 -- fixed name in our temp dir
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	rec, err := s.db.Lookup(ctx, p.SessionID)
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	if err := s.blobs.Put(keys.ForProject(ctx, rec.ProjectID), id, f); err != nil {
		_ = s.blobs.Remove(context.WithoutCancel(ctx), id)
		return "", err
	}
	return id, nil
}

func (s *Service) copyBlob(ctx context.Context, id, path string) error {
	in, err := s.blobs.Open(ctx, id)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := safefile.CreateFile(path, 0o600) // inside our temp dir
	if err != nil {
		return err
	}
	if _, err = out.ReadFrom(in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
