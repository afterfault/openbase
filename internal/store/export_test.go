// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

// ProjectPurge exposes the purge statements to the schema check in
// project_delete_integration_test.go.
var ProjectPurge = projectPurge

// PurgeTables names the tables of ProjectPurge in order.
func PurgeTables() []string {
	t := make([]string, len(projectPurge))
	for i, p := range projectPurge {
		t[i] = p.table
	}
	return t
}

// SetPurgeBatch makes each committed purge batch remove n rows and call after
// once committed, until the returned restore runs.
func SetPurgeBatch(n int, after func()) (restore func()) {
	oldN, oldAfter := purgeBatch, purgeBatched
	purgeBatch, purgeBatched = n, after
	return func() { purgeBatch, purgeBatched = oldN, oldAfter }
}
