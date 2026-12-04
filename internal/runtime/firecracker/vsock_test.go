// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fc") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// fakeGuest answers Firecracker's vsock handshake and one GuestRequest per
// connection, the way the guest init does.
func fakeGuest(t *testing.T, sock string, answer func(GuestRequest) GuestReply) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close() //nolint:errcheck // test
				br := bufio.NewReader(c)
				line, _ := br.ReadString('\n')
				if line != "CONNECT 52\n" {
					_, _ = c.Write([]byte("ERR\n"))
					return
				}
				_, _ = c.Write([]byte("OK 1073741824\n"))
				var req GuestRequest
				b, _ := br.ReadBytes('\n')
				if json.Unmarshal(b, &req) != nil {
					return
				}
				out, _ := json.Marshal(answer(req))
				_, _ = c.Write(append(out, '\n'))
			}()
		}
	}()
}

func TestGuestCallWaitsForTheGuest(t *testing.T) {
	sock := filepath.Join(shortDir(t), "v.sock")
	// The socket appears only after a while, as after a restore.
	time.AfterFunc(80*time.Millisecond, func() {
		fakeGuest(t, sock, func(r GuestRequest) GuestReply {
			return GuestReply{OK: true, Rand: r.IP + "/" + r.MAC}
		})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rep, err := GuestCall(ctx, sock, GuestRequest{Op: "identity", IP: "10.0.0.2", MAC: "06:00:0a:00:00:02"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rand != "10.0.0.2/06:00:0a:00:00:02" {
		t.Fatalf("reply %+v", rep)
	}
}

func TestGuestCallReportsGuestErrors(t *testing.T) {
	sock := filepath.Join(shortDir(t), "v.sock")
	fakeGuest(t, sock, func(GuestRequest) GuestReply { return GuestReply{Error: "SIOCSIFADDR: invalid argument"} })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := GuestCall(ctx, sock, GuestRequest{Op: "identity"}); err == nil || !strings.Contains(err.Error(), "SIOCSIFADDR") {
		t.Fatalf("err = %v", err)
	}
}

func TestGuestCallGivesUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := GuestCall(ctx, filepath.Join(shortDir(t), "none.sock"), GuestRequest{Op: "status"}); err == nil {
		t.Fatal("no guest, no error")
	}
}
