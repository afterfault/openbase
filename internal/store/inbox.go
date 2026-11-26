// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Inbox is a disposable test mailbox owned by a project.
type Inbox struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	Address   string    `json:"address"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// InboxMessage is one message delivered to an inbox.
type InboxMessage struct {
	ID         string    `json:"id"`
	InboxID    string    `json:"inboxId"`
	ReceivedAt time.Time `json:"receivedAt"`
	From       string    `json:"from"`
	To         []string  `json:"to"`
	Subject    string    `json:"subject"`
	Text       string    `json:"text"`
	HTML       string    `json:"html"`
	Links      []string  `json:"links"`
	Size       int64     `json:"size"`
}

const (
	inboxCols   = "id,project_id,address,created_at,expires_at"
	messageCols = "id,inbox_id,received_at,sender,recipients,subject,text_body,html_body,links,size"
)

func scanInbox(row pgx.Row) (Inbox, error) {
	var b Inbox
	err := row.Scan(&b.ID, &b.ProjectID, &b.Address, &b.CreatedAt, &b.ExpiresAt)
	return b, missing(err)
}

func scanMessage(row pgx.Row) (InboxMessage, error) {
	var m InboxMessage
	err := row.Scan(&m.ID, &m.InboxID, &m.ReceivedAt, &m.From, &m.To, &m.Subject, &m.Text, &m.HTML, &m.Links, &m.Size)
	return m, missing(err)
}

// CreateInbox registers an address for a project until expires. Addresses are
// stored lower-case and are unique across projects.
func (s *Store) CreateInbox(ctx context.Context, project, address string, expires time.Time) (Inbox, error) {
	return scanInbox(s.db.QueryRow(ctx, "INSERT INTO inboxes(project_id,address,expires_at) VALUES($1,lower($2),$3) RETURNING "+inboxCols,
		project, address, expires))
}

// InboxByAddress finds a live inbox by address in any project, for SMTP
// delivery. Unknown and expired addresses return contract.ErrNotFound.
func (s *Store) InboxByAddress(ctx context.Context, address string) (Inbox, error) {
	return scanInbox(s.db.QueryRow(ctx, "SELECT "+inboxCols+" FROM inboxes WHERE address=lower($1) AND expires_at>now()", address))
}

// ProjectInbox finds a live inbox of the project by ID or address.
func (s *Store) ProjectInbox(ctx context.Context, project, idOrAddress string) (Inbox, error) {
	return scanInbox(s.db.QueryRow(ctx, "SELECT "+inboxCols+" FROM inboxes WHERE project_id=$1 AND (id=$2 OR address=lower($2)) AND expires_at>now()",
		project, idOrAddress))
}

// InboxCaps bound what a project's inboxes keep. Zero means no cap.
type InboxCaps struct {
	PerInbox     int   // messages kept per inbox
	ProjectBytes int64 // message bytes kept across the project's inboxes
}

// AddInboxMessage stores a received message; the ID and receive time are
// assigned here. It then evicts the oldest messages past caps: first in the
// message's inbox, then across its project.
func (s *Store) AddInboxMessage(ctx context.Context, m InboxMessage, caps InboxCaps) (InboxMessage, error) {
	to, links := m.To, m.Links
	if to == nil {
		to = []string{}
	}
	if links == nil {
		links = []string{}
	}
	var out InboxMessage
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		out, err = scanMessage(tx.QueryRow(ctx, `INSERT INTO inbox_messages(inbox_id,sender,recipients,subject,text_body,html_body,links,size)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+messageCols, m.InboxID, m.From, to, m.Subject, m.Text, m.HTML, links, m.Size))
		if err != nil {
			return err
		}
		if caps.PerInbox > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM inbox_messages WHERE id IN (SELECT id FROM inbox_messages WHERE inbox_id=$1
				ORDER BY received_at DESC, id DESC OFFSET $2)`, m.InboxID, caps.PerInbox); err != nil {
				return err
			}
		}
		if caps.ProjectBytes > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM inbox_messages WHERE id IN (SELECT id FROM (
				SELECT m.id, sum(m.size) OVER (ORDER BY m.received_at DESC, m.id DESC) AS kept
				FROM inbox_messages m JOIN inboxes b ON b.id=m.inbox_id
				WHERE b.project_id=(SELECT project_id FROM inboxes WHERE id=$1)) t WHERE kept>$2)`, m.InboxID, caps.ProjectBytes); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// InboxMessages returns up to limit messages of an inbox received after
// since, oldest first.
func (s *Store) InboxMessages(ctx context.Context, inboxID string, since time.Time, limit int) ([]InboxMessage, error) {
	rows, err := s.db.Query(ctx, "SELECT "+messageCols+" FROM inbox_messages WHERE inbox_id=$1 AND received_at>$2 ORDER BY received_at,id LIMIT $3",
		inboxID, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []InboxMessage{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// ExpireInboxes deletes inboxes, and their messages, that expired at or
// before now, and returns how many it deleted.
func (s *Store) ExpireInboxes(ctx context.Context, now time.Time) (int, error) {
	tag, err := s.db.Exec(ctx, "DELETE FROM inboxes WHERE expires_at<=$1", now)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
