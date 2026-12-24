// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux && integration

package firecracker

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A new tap must be free for its Firecracker to open, also while other
// processes start: a child that inherits the creating descriptor holds the tap.
func TestCreateTapWhileProcessesStart(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		t.Skip(err)
	}
	const name = "obtaptest0"
	_ = deleteLink(name)
	defer func() { _ = deleteLink(name) }()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = exec.CommandContext(t.Context(), "/bin/true").Run()
				}
			}
		})
	}
	defer wg.Wait()
	defer close(stop)
	busy := 0
	const rounds = 100
	for range rounds {
		if err := createTap(name); err != nil {
			t.Fatal(err)
		}
		if err := attachOnce(name); err != nil {
			busy++
		}
		if err := deleteLink(name); err != nil {
			t.Fatal(err)
		}
	}
	if busy != 0 {
		t.Fatalf("%d of %d new taps were busy", busy, rounds)
	}
}

// attachOnce opens the tap as Firecracker does, and lets it go. No process
// starts meanwhile, so that only createTap's own descriptor can leak.
func attachOnce(name string) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var ifr struct {
		name  [unix.IFNAMSIZ]byte
		flags uint16
		_     [22]byte
	}
	copy(ifr.name[:], name)
	ifr.flags = unix.IFF_TAP | unix.IFF_NO_PI | unix.IFF_VNET_HDR
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETIFF), uintptr(unsafe.Pointer(&ifr))); e != 0 { //nolint:gosec // TUNSETIFF takes a pointer to struct ifreq
		return e
	}
	return nil
}
