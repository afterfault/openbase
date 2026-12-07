// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package logins

import (
	"context"
	"fmt"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// Sync keeps one browser context in step with a saved login: Restore
// writes the login into the context when it starts, and Save writes back
// what changed since. Both `openbase b --profile` sessions and MCP
// connections with a login use it. A Sync is not safe for concurrent use.
type Sync struct {
	Dir, Name string
	// synced is what the context last read from or wrote to the login.
	synced browser.State
	// plainNoted: Save said once that the login is saved unencrypted.
	plainNoted bool
}

// Restore writes the saved login into a new browser context, from its
// first tab, and leaves that tab blank. It returns a note for the person.
func (s *Sync) Restore(ctx context.Context, b *browser.Browser) (string, error) {
	st, err := Load(s.Dir, s.Name)
	if err == nil {
		err = restore(ctx, b, st)
	}
	if err != nil {
		return "", fmt.Errorf("login profile %s: %w", s.Name, err)
	}
	s.synced = st
	return fmt.Sprintf("login profile %s: %d cookie(s) and the storage of %d site(s) restored", s.Name, len(st.Cookies), len(st.Origins)), nil
}

func restore(ctx context.Context, b *browser.Browser, st browser.State) error {
	if err := b.SetStateCookies(ctx, st.Cookies, false); err != nil {
		return err
	}
	if len(st.Origins) == 0 {
		return nil
	}
	_, tab := b.Tabs()
	if tab == "" {
		var err error
		if tab, err = b.NewTab(ctx, "about:blank"); err != nil {
			return err
		}
	}
	if err := b.RestoreLocalStorage(ctx, tab, st.Origins); err != nil {
		return err
	}
	_, err := b.Navigate(ctx, tab, "about:blank", 10*time.Second)
	return err
}

// Save writes what changed in the context's cookies and storage to the
// login. note says, the first time it applies, that the login was saved
// unencrypted; err is for the log, since the call it follows succeeded.
func (s *Sync) Save(ctx context.Context, b *browser.Browser) (note string, err error) {
	list, err := b.StateCookies(ctx)
	if err != nil {
		return "", fmt.Errorf("read the cookies for login profile %s: %w", s.Name, err)
	}
	after := browser.State{Cookies: list, Origins: b.LocalStorage(ctx)}
	changed, err := Update(s.Dir, s.Name, s.synced, after)
	if err != nil {
		return "", fmt.Errorf("save login profile %s: %w", s.Name, err)
	}
	if why := Plain(); changed && why != "" && !s.plainNoted {
		s.plainNoted = true
		note = "login profile " + s.Name + " saved unencrypted: " + why
	}
	// Origins no tab shows now keep what was synced for them.
	merged := after.Origins
	for _, o := range s.synced.Origins {
		found := false
		for _, n := range after.Origins {
			found = found || n.Origin == o.Origin
		}
		if !found {
			merged = append(merged, o)
		}
	}
	s.synced = browser.State{Cookies: after.Cookies, Origins: merged}
	return note, nil
}
