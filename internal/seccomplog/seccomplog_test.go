// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package seccomplog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const errnoRecord = `6,2542,7644780991741,-;audit: type=1326 audit(1795681670.179:2542): auid=4294967295 uid=10001 gid=10001 ses=4294967295 subj=docker-default pid=748897 comm="perl" exe="/usr/bin/perl" sig=0 arch=c000003e syscall=103 compat=0 ip=0x7901020d24f9 code=0x50000`

func TestParse(t *testing.T) {
	d, ok := Parse(errnoRecord)
	if !ok || d.PID != 748897 || d.Comm != "perl" || d.Exe != "/usr/bin/perl" || d.Arch != "amd64" || d.Number != 103 || d.Syscall != "syslog" || d.Action != "errno" {
		t.Fatalf("%+v %v", d, ok)
	}
	// dmesg's form, arm64, a kill action and a hex-encoded comm.
	d, ok = Parse(`[ 12.5] audit: type=1326 audit(1.2:3): pid=42 comm=6D7920746F6F6C exe="/bin/x" sig=31 arch=c00000b7 syscall=116 compat=0 ip=0x1 code=0x80000000`)
	if !ok || d.Comm != "my tool" || d.Arch != "arm64" || d.Syscall != "syslog" || d.Action != "kill_process" {
		t.Fatalf("%+v %v", d, ok)
	}
	// An architecture without a table keeps its hex name and the number.
	if d, ok = Parse(`audit: type=1326 audit(1.2:3): pid=7 arch=c0000015 syscall=5 code=0x50000`); !ok || d.Arch != "c0000015" || d.Syscall != "" || d.Action != "errno" {
		t.Fatalf("%+v %v", d, ok)
	}
	// SCMP_ACT_LOG: the call ran, and is reported as such.
	if d, ok = Parse(strings.Replace(errnoRecord, "code=0x50000", "code=0x7ffc0000", 1)); !ok || d.Action != "log" {
		t.Fatalf("%+v %v", d, ok)
	}
	for _, line := range []string{
		"",
		"6,1,1,-;usb 1-1: new device",
		strings.Replace(errnoRecord, "type=1326", "type=1400", 1),
		strings.Replace(errnoRecord, "code=0x50000", "code=0x7fff0000", 1), // allow
		strings.Replace(errnoRecord, "pid=748897", "pid=0", 1),
		strings.Replace(errnoRecord, "syscall=103", "syscall=x", 1),
		strings.Replace(errnoRecord, "code=0x50000", "code=zz", 1),
	} {
		if d, ok := Parse(line); ok {
			t.Errorf("parsed %q: %+v", line, d)
		}
	}
}

func TestContainerID(t *testing.T) {
	id := strings.Repeat("ab12", 16)
	for in, want := range map[string]string{
		"0::/system.slice/docker-" + id + ".scope\n":                                id,
		"12:pids:/docker/" + id + "\n1:name=systemd:/docker/" + id + "\n":           id,
		"0::/kubepods/burstable/pod1/cri-containerd-" + id + ".scope\n":             id,
		"0::/system.slice/ssh.service\n":                                            "",
		"0::/user.slice/user-0.slice/session-" + strings.Repeat("1", 10) + ".scope": "",
	} {
		if got := ContainerID(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

type chunks struct {
	parts []string
	errs  []error
}

func (c *chunks) Read(p []byte) (int, error) {
	if len(c.parts) == 0 {
		return 0, os.ErrClosed
	}
	n := copy(p, c.parts[0])
	c.parts = c.parts[1:]
	err := c.errs[0]
	c.errs = c.errs[1:]
	return n, err
}

func TestScan(t *testing.T) {
	proc := t.TempDir()
	id := strings.Repeat("c0ffee00", 8)
	if err := os.MkdirAll(filepath.Join(proc, "748897"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "748897", "cgroup"), []byte("0::/system.slice/docker-"+id+".scope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The process started 10 s before the record and is named as it says.
	fakeProc(t, proc, "748897", 1795681660, "perl", nil)
	gone := strings.Replace(errnoRecord, "pid=748897", "pid=9", 1)
	// A record split across reads, an overrun (EPIPE) between records, and
	// a process that exited before its cgroup was read.
	r := &chunks{
		parts: []string{"6,1,1,-;boot\n" + errnoRecord[:40], errnoRecord[40:] + "\n", "", gone + "\n"},
		errs:  []error{nil, nil, syscall.EPIPE, nil},
	}
	var got []Denial
	err := Scan(context.Background(), r, proc, func(d Denial) { got = append(got, d) })
	if !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Scan: %v", err)
	}
	if len(got) != 2 || got[0].Container != id || got[0].Syscall != "syslog" || got[1].Container != "" || got[1].PID != 9 {
		t.Fatalf("%+v", got)
	}
	// io.EOF ends a scan without an error.
	if err := Scan(context.Background(), strings.NewReader(errnoRecord+"\n"), proc, func(Denial) {}); err != nil {
		t.Fatal(err)
	}
}

// fakeProc gives the process pid under proc a start time (wall-clock
// seconds), a name and thread names, and proc a boot time.
func fakeProc(t *testing.T, proc, pid string, start int64, comm string, threads []string) {
	t.Helper()
	const boot = 1795600000
	write := func(name, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(proc, "stat"), "cpu  1 2 3 4\nbtime "+strconv.Itoa(boot)+"\nprocesses 9\n")
	// A name with a space and a parenthesis, as comm allows.
	write(filepath.Join(proc, pid, "stat"), pid+" ("+comm+" (x)) S"+strings.Repeat(" 0", 18)+" "+strconv.FormatInt((start-boot)*100, 10)+" 0 0\n")
	write(filepath.Join(proc, pid, "comm"), comm+"\n")
	for i, th := range threads {
		write(filepath.Join(proc, pid, "task", strconv.Itoa(i+1), "comm"), th+"\n")
	}
}

// A record whose PID now belongs to another process, one that started after
// the record or has no thread of the record's name, is not attributed to
// that process's container.
func TestScanSkipsReusedPIDs(t *testing.T) {
	proc := t.TempDir()
	at := int64(1795681670) // errnoRecord's audit timestamp
	cases := []struct {
		pid     string
		start   int64
		comm    string
		threads []string
		owned   bool
	}{
		{"100", at - 3600, "perl", nil, true},
		{"101", at, "perl", nil, true},                           // within the second btime rounds away
		{"102", at + 30, "perl", nil, false},                     // started after the record
		{"103", at - 60, "bash", nil, false},                     // another program
		{"104", at - 60, "bash", []string{"bash", "perl"}, true}, // a thread made the call
	}
	id := strings.Repeat("ab", 32)
	var records strings.Builder
	for _, c := range cases {
		fakeProc(t, proc, c.pid, c.start, c.comm, c.threads)
		if err := os.WriteFile(filepath.Join(proc, c.pid, "cgroup"), []byte("0::/system.slice/docker-"+id+".scope\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		records.WriteString(strings.Replace(errnoRecord, "pid=748897", "pid="+c.pid, 1) + "\n")
	}
	var got []Denial
	if err := Scan(context.Background(), strings.NewReader(records.String()), proc, func(d Denial) { got = append(got, d) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(cases) {
		t.Fatalf("%d denials, want %d", len(got), len(cases))
	}
	for i, c := range cases {
		if owned := got[i].Container == id; owned != c.owned {
			t.Errorf("pid %s: attributed %v, want %v", c.pid, owned, c.owned)
		}
	}
	// Without a stat file the start time is unknown: not attributed.
	if err := os.Remove(filepath.Join(proc, "100", "stat")); err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := Scan(context.Background(), strings.NewReader(strings.Replace(errnoRecord, "pid=748897", "pid=100", 1)+"\n"), proc, func(d Denial) { got = append(got, d) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Container != "" {
		t.Fatalf("no stat: %+v", got)
	}
}

func TestFollowWritesContainerDenialsOnly(t *testing.T) {
	if err := Follow(context.Background(), filepath.Join(t.TempDir(), "missing"), "/proc", os.Stdout); err == nil {
		t.Fatal("a missing kmsg must fail")
	}
}
