// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"regexp"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

var challengeID = regexp.MustCompile(`^chl_[0-9a-f]{16}$`)

// challengeBatch is the most challenges one agent report may carry.
const challengeBatch = 50

// listChallenges returns the CAPTCHAs and bot challenges on a running
// session's pages, checked now; ?screenshots=1 adds a JPEG of each page.
func (a *API) listChallenges(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, err := a.service.Challenges(r.Context(), record, r.URL.Query().Get("screenshots") == "1")
	if err != nil {
		return err
	}
	write(w, 200, contract.ChallengeList{Challenges: list})
	return nil
}

// receiveChallenges turns a stealth session's challenge report into
// session.challenge webhooks.
func (a *API) receiveChallenges(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if !record.Live() {
		fail(w, contract.ErrNotFound)
		return
	}
	var v contract.ChallengeReport
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&v); err != nil || len(v.Detected)+len(v.Resolved) > challengeBatch {
		fail(w, bad("invalid challenge report"))
		return
	}
	for _, list := range [][]contract.Challenge{v.Detected, v.Resolved} {
		for _, c := range list {
			if err := checkChallenge(c); err != nil {
				fail(w, err)
				return
			}
		}
	}
	a.service.ChallengesReported(record.ProjectID, id, v)
	w.WriteHeader(http.StatusNoContent)
}

func checkChallenge(c contract.Challenge) error {
	switch c.Vendor {
	case contract.ChallengeCloudflare, contract.ChallengeRecaptcha, contract.ChallengeHCaptcha, contract.ChallengeDataDome, contract.ChallengePerimeterX:
	default:
		return bad("invalid challenge report: unknown vendor")
	}
	switch c.Kind {
	case contract.ChallengeInterstitial, contract.ChallengeWidget, contract.ChallengePuzzle, contract.ChallengeInvisible:
	default:
		return bad("invalid challenge report: unknown kind")
	}
	if !challengeID.MatchString(c.ID) || len(c.URL) > 8192 || len(c.SiteKey) > 256 || len(c.TargetID) > 64 {
		return bad("invalid challenge report")
	}
	if c.Screenshot != "" {
		if _, err := base64.StdEncoding.DecodeString(c.Screenshot); err != nil {
			return bad("invalid challenge report: screenshot")
		}
	}
	return nil
}
