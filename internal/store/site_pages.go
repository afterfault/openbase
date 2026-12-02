// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"
)

// SitePage is a page a project's agents reached: its host and path (no query
// string), its title, how many loads reached it and when the last one did.
type SitePage struct {
	Host   string
	Path   string
	Title  string
	Hits   int
	SeenAt time.Time
}

// maxSitePages bounds the pages kept per project and host; the least
// recently reached go first.
const maxSitePages = 200

// RecordSitePage remembers that a project's agent reached a page.
func (s *Store) RecordSitePage(ctx context.Context, project, host, path, title string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO site_pages (project_id,host,path,title) VALUES ($1,$2,$3,$4)
		ON CONFLICT (project_id,host,path) DO UPDATE SET hits=site_pages.hits+1, seen_at=now(),
		title=CASE WHEN EXCLUDED.title<>'' THEN EXCLUDED.title ELSE site_pages.title END`, project, host, path, title)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `DELETE FROM site_pages WHERE project_id=$1 AND host=$2 AND path IN
		(SELECT path FROM site_pages WHERE project_id=$1 AND host=$2 ORDER BY seen_at DESC OFFSET $3)`, project, host, maxSitePages)
	return err
}

// SitePages lists the pages a project's agents reached on a site (the host
// is domain or under it) since a time, most recent first, at most 1000.
func (s *Store) SitePages(ctx context.Context, project, domain string, since time.Time) ([]SitePage, error) {
	rows, err := s.db.Query(ctx, `SELECT host,path,title,hits,seen_at FROM site_pages
		WHERE project_id=$1 AND (host=$2 OR host LIKE '%.' || $2) AND seen_at>$3 ORDER BY seen_at DESC LIMIT 1000`, project, domain, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SitePage
	for rows.Next() {
		var p SitePage
		if err := rows.Scan(&p.Host, &p.Path, &p.Title, &p.Hits, &p.SeenAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ExpireSitePages deletes pages last reached before now minus retention, and
// returns how many.
func (s *Store) ExpireSitePages(ctx context.Context, retention time.Duration) (int64, error) {
	tag, err := s.db.Exec(ctx, "DELETE FROM site_pages WHERE seen_at<now()-$1*interval '1 millisecond'", retention.Milliseconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
