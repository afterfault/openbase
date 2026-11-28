// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A checkpoint that is gone by the time the agent fetches it (superseded by
// a clean save, or replaced) leaves the profile as the newest state: the
// session starts. Any other failure still refuses the start.
func TestCookieCheckpointGone(t *testing.T) {
	code := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer srv.Close()
	st := testState(t, srv.URL)
	source := srv.URL + "/internal/v1/sessions/s1/cookies"
	if err := st.restoreCookieJournal(t.Context(), "", source); err != nil {
		t.Fatalf("a checkpoint that is gone failed the start: %v", err)
	}
	code = http.StatusInternalServerError
	if err := st.restoreCookieJournal(t.Context(), "", source); err == nil {
		t.Fatal("a checkpoint that could not be read was ignored")
	}
}
