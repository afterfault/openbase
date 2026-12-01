// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/store"
	"github.com/google/uuid"
)

const maxArchive = 50 << 20

func validateArchive(f io.ReaderAt, size int64) error {
	if size < 1 || size > maxArchive {
		return bad("extension must be a zip of at most 50 MiB")
	}
	z, err := zip.NewReader(f, size)
	if err != nil || len(z.File) > 5000 {
		return bad("invalid extension zip")
	}
	paths := make(map[string]bool)
	manifest := ""
	var expanded uint64
	for _, file := range z.File {
		name := strings.TrimSuffix(file.Name, "/")
		if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00,") || paths[name] {
			return bad("invalid extension archive path")
		}
		paths[name] = true
		if file.FileInfo().IsDir() {
			continue
		}
		if !file.Mode().IsRegular() {
			return bad("extension entries must be regular files")
		}
		if file.UncompressedSize64 > maxArchive-expanded {
			return bad("expanded extension exceeds 50 MiB")
		}
		expanded += file.UncompressedSize64
		if path.Base(name) == "manifest.json" {
			if manifest != "" || strings.Count(name, "/") > 1 {
				return bad("extension requires one root or single-folder manifest.json")
			}
			manifest = name
		}
	}
	if manifest == "" {
		return bad("extension requires a manifest.json at the root or in a single folder")
	}
	prefix := strings.TrimSuffix(manifest, "manifest.json")
	for _, file := range z.File {
		if !strings.HasPrefix(file.Name, prefix) {
			return bad("extension must contain a single top-level folder")
		}
		if file.FileInfo().IsDir() {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			return bad("invalid zip entry")
		}
		err = checkEntry(rc, file, manifest)
		closeErr := rc.Close()
		if err != nil || closeErr != nil {
			return bad("invalid extension content or manifest.json")
		}
	}
	return nil
}
func checkEntry(r io.Reader, f *zip.File, manifest string) error {
	reader := io.LimitReader(r, int64(f.UncompressedSize64)+1) // #nosec G115 -- bounded to maxArchive above.
	if f.Name != manifest {
		_, err := io.Copy(io.Discard, reader)
		return err
	}
	var m struct {
		Name, Version   string
		ManifestVersion int `json:"manifest_version"`
	}
	dec := json.NewDecoder(reader)
	if err := dec.Decode(&m); err != nil {
		return err
	}
	if m.Name == "" || m.Version == "" || (m.ManifestVersion != 2 && m.ManifestVersion != 3) {
		return errors.New("invalid manifest")
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return errors.New("invalid manifest trailer")
	}
	return nil
}
func (a *API) upload(w http.ResponseWriter, r *http.Request, p store.Project) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxArchive+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil { // #nosec G120 -- MaxBytesReader above caps the entire request.
		return bad("expected multipart file of at most 50 MiB")
	}
	form := r.MultipartForm
	defer func() { _ = form.RemoveAll() }()
	for _, id := range form.Value["projectId"] {
		if id != p.ID {
			return contract.ErrUnauthorized
		}
	}
	files := form.File["file"]
	if len(form.File) != 1 || len(files) != 1 || files[0].Filename == "" {
		return bad("expected a single file field")
	}
	file, err := files[0].Open()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err := validateArchive(file, files[0].Size); err != nil {
		return err
	}
	id := uuid.NewString()
	v, err := a.db.UploadExtension(r.Context(), id, p.ID, files[0].Filename, func() error { return a.blobs.Put(keys.ForProject(r.Context(), p.ID), id, file) })
	if err != nil {
		return err
	}
	write(w, 200, v)
	return nil
}
func (a *API) getExtension(w http.ResponseWriter, r *http.Request, p store.Project) error {
	v, err := a.db.Extension(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, v)
	return nil
}
func (a *API) removeExtension(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.db.DeleteExtension(r.Context(), p.ID, r.PathValue("id")); err != nil {
		return err
	}
	if err := a.db.CollectExtensions(r.Context(), a.blobs.Remove); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
