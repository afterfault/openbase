// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/afterfault/openbase/internal/safefile"
)

// A diff checkpoint is a memory file in which Firecracker wrote only the
// pages the guest wrote since its last snapshot or restore, leaving a hole
// for every other page. fillHoles completes it from the memory file the
// guest's memory equalled at that last snapshot or restore (its image), which
// is never written again, so the copy can run after the source resumes.

// pageSize is the guest page size Firecracker writes diff snapshots in.
const pageSize = 4096

// exactHoles checks that files in dir report a hole exactly where no page was
// written and data where one was, even a page of zeros, so fillHoles can
// tell the pages a diff snapshot wrote from the ones it left out. A tmpfs
// with huge pages fails (one written page makes 2 MiB of data), as does a
// filesystem that stores zero blocks as holes.
func exactHoles(dir string) error {
	f, err := os.CreateTemp(dir, ".holes-")
	if err != nil {
		return err
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	const size = 8 << 20
	page := bytes.Repeat([]byte{0xa5}, pageSize)
	written := []int64{3<<20 + pageSize, 5<<20 + pageSize}
	if err := f.Truncate(size); err != nil {
		return err
	}
	if _, err := f.WriteAt(page, written[0]); err != nil {
		return err
	}
	if _, err := f.WriteAt(make([]byte, pageSize), written[1]); err != nil {
		return err
	}
	var got []int64
	if err := dataRanges(f, size, func(off, end int64) error {
		got = append(got, off, end)
		return nil
	}); err != nil {
		return err
	}
	want := []int64{written[0], written[0] + pageSize, written[1], written[1] + pageSize}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		return fmt.Errorf("firecracker: %s does not keep the holes of sparse files page by page (one written page in 8 MiB reads as data at %v), so diff checkpoints cannot be completed there; use another directory or OPENBASE_FIRECRACKER_CHECKPOINTS=full", dir, got)
	}
	return nil
}

// dataRanges calls fn for each range of f, below size, that holds data.
func dataRanges(f *os.File, size int64, fn func(off, end int64) error) error {
	fd := int(f.Fd()) //nolint:gosec // a file descriptor fits an int
	for off := int64(0); off < size; {
		data, err := unix.Seek(fd, off, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			return nil // only a hole is left
		}
		if err != nil {
			return err
		}
		if data >= size {
			return nil
		}
		hole, err := unix.Seek(fd, data, unix.SEEK_HOLE)
		if err != nil {
			return err
		}
		hole = min(hole, size)
		if err := fn(data, hole); err != nil {
			return err
		}
		off = hole
	}
	return nil
}

// fillHoles completes the diff snapshot memory file mem with image, the file
// the guest's memory equalled at its previous snapshot or restore: every
// hole in mem is copied from the same range of image. It returns the bytes
// Firecracker wrote, the rest having been copied.
func fillHoles(mem string, image *os.File) (written int64, err error) {
	root, err := os.OpenRoot(filepath.Dir(mem))
	if err != nil {
		return 0, err
	}
	f, err := root.OpenFile(filepath.Base(mem), os.O_RDWR, 0)
	_ = root.Close() // the open file stays usable
	if err != nil {
		return 0, err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	is, err := image.Stat()
	if err != nil {
		return 0, err
	}
	ms, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := is.Size()
	if ms.Size() != size {
		return 0, fmt.Errorf("firecracker: diff snapshot memory is %d bytes, its base %d", ms.Size(), size)
	}
	var off int64
	err = dataRanges(f, size, func(data, hole int64) error {
		if err := copyRange(f, image, off, data-off); err != nil {
			return err
		}
		written += hole - data
		off = hole
		return nil
	})
	if err != nil {
		return 0, err
	}
	return written, copyRange(f, image, off, size-off)
}

// copyRange copies n bytes at off from src to the same offset in dst, in the
// kernel when it can.
func copyRange(dst, src *os.File, off, n int64) error {
	in, out := int(src.Fd()), int(dst.Fd()) //nolint:gosec // file descriptors fit an int
	for n > 0 {
		soff, doff := off, off
		c, err := unix.CopyFileRange(in, &soff, out, &doff, int(min(n, 1<<30)), 0)
		if err != nil {
			if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
				return copyRangeBuffered(dst, src, off, n)
			}
			return err
		}
		if c == 0 {
			return io.ErrUnexpectedEOF
		}
		off += int64(c)
		n -= int64(c)
	}
	return nil
}

func copyRangeBuffered(dst, src *os.File, off, n int64) error {
	_, err := io.CopyBuffer(io.NewOffsetWriter(dst, off), io.NewSectionReader(src, off, n), make([]byte, 1<<20))
	return err
}

// hasRoom refuses a checkpoint that would not fit in dir.
func hasRoom(dir string, need int64) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return err
	}
	free := int64(st.Bavail) * st.Bsize //nolint:gosec // a filesystem's free bytes fit an int64
	if free < need {
		return fmt.Errorf("firecracker: no room for a checkpoint in %s: %d MiB free, it needs %d MiB", dir, free>>20, need>>20)
	}
	return nil
}

// bootFile records, in a checkpoint's directory, the boot its files were
// written in. Checkpoints are not synced to disk, so after the host restarts
// their files may be incomplete, and Restore refuses them.
const bootFile = "boot"

func bootID() ([]byte, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return bytes.TrimSpace(b), err
}

func writeBoot(dir string) error {
	id, err := bootID()
	if err != nil {
		return err
	}
	return safefile.Create(filepath.Join(dir, bootFile), id, 0o600)
}

// sameBoot reports whether the checkpoint in dir was written since the host
// last started. A checkpoint without the record predates unsynced
// checkpoints: its files were synced.
func sameBoot(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, bootFile)) // #nosec G304 -- a checkpoint directory this driver names
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	id, ierr := bootID()
	return err == nil && ierr == nil && bytes.Equal(bytes.TrimSpace(b), id)
}
