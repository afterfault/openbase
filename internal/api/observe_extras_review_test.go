// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// One map upload at a time per project, and at most cap(mapUploads) across
// the control plane: a request over that waits instead of building another.
func TestCreateResourceMapBounded(t *testing.T) {
	a := &API{}
	req := func(ctx context.Context) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/v1/x/resource-maps", strings.NewReader("{}")).WithContext(ctx)
	}
	mapProjects.Store("p-busy", true)
	defer mapProjects.Delete("p-busy")
	var pr problem
	if err := a.createResourceMap(httptest.NewRecorder(), req(context.Background()), store.Project{ID: "p-busy"}); !errors.As(err, &pr) || pr.code != http.StatusTooManyRequests {
		t.Fatalf("second upload of a project: %v", err)
	}
	for range cap(mapUploads) {
		mapUploads <- struct{}{}
	}
	defer func() {
		for range cap(mapUploads) {
			<-mapUploads
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := a.createResourceMap(httptest.NewRecorder(), req(ctx), store.Project{ID: "p-other"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("upload past the limit: %v", err)
	}
	if _, busy := mapProjects.Load("p-other"); busy {
		t.Fatal("a refused upload left its project marked busy")
	}
}
