// Package seccomplog turns the kernel's seccomp audit records (type 1326,
// written for filters loaded with SECCOMP_FILTER_FLAG_LOG) into sandbox
// denials naming the container, process and system call.
package seccomplog

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// Denial is one system call a seccomp filter refused, or allowed and logged
// (an SCMP_ACT_LOG rule, Action "log").
type Denial struct {
	// Container is the Docker container ID of the process, from its cgroup;
	// empty when the process is not in a container or exited before it was
	// looked up.
	Container string `json:"container,omitempty"`
	PID       int    `json:"pid"`
	Comm      string `json:"comm,omitempty"`
	Exe       string `json:"exe,omitempty"`
	// Arch is amd64, arm64, 386, arm or the audit architecture in hex.
	Arch    string `json:"arch"`
	Number  int    `json:"number"`
	Syscall string `json:"syscall,omitempty"`
	// Action is what the filter did: errno, kill_process, kill_thread, trap,
	// trace, user_notif, or log (the call ran). The kernel's record masks
	// the errno value out.
	Action string `json:"action"`
}

var field = regexp.MustCompile(`(\w+)=("[^"]*"|\S+)`)
var hexValue = regexp.MustCompile(`^(?:[0-9A-F]{2})+$`)

// Parse reads one /dev/kmsg record or dmesg line. It reports false for any
// line that is not a seccomp record of a refused or SCMP_ACT_LOG call.
func Parse(line string) (Denial, bool) {
	i := strings.Index(line, "type=1326 ")
	if i < 0 {
		return Denial{}, false
	}
	f := map[string]string{}
	for _, m := range field.FindAllStringSubmatch(line[i:], -1) {
		v := m[2]
		if q, ok := strings.CutPrefix(v, `"`); ok {
			v = strings.TrimSuffix(q, `"`)
		} else if hexValue.MatchString(v) && (m[1] == "comm" || m[1] == "exe") {
			// The kernel writes a name with spaces or quotes as bare hex.
			if b, err := hex.DecodeString(v); err == nil {
				v = string(b)
			}
		}
		f[m[1]] = v
	}
	pid, err := strconv.Atoi(f["pid"])
	if err != nil || pid <= 0 {
		return Denial{}, false
	}
	nr, err := strconv.Atoi(f["syscall"])
	if err != nil || nr < 0 {
		return Denial{}, false
	}
	code, err := strconv.ParseUint(strings.TrimPrefix(f["code"], "0x"), 16, 32)
	if err != nil {
		return Denial{}, false
	}
	act, ok := action(uint32(code))
	if !ok {
		return Denial{}, false
	}
	d := Denial{PID: pid, Comm: f["comm"], Exe: f["exe"], Arch: archName(f["arch"]), Number: nr, Action: act}
	d.Syscall = Name(d.Arch, nr)
	return d, true
}

// action names the action of a record's code (the kernel logs the return
// value's action bits only); false for allow, which is never a finding.
func action(code uint32) (string, bool) {
	switch code & 0xffff0000 {
	case 0x80000000:
		return "kill_process", true
	case 0x00000000:
		return "kill_thread", true
	case 0x00030000:
		return "trap", true
	case 0x00050000:
		return "errno", true
	case 0x7fc00000:
		return "user_notif", true
	case 0x7ff00000:
		return "trace", true
	case 0x7ffc0000:
		return "log", true
	}
	return "", false
}

func archName(a string) string {
	switch strings.ToLower(a) {
	case "c000003e":
		return "amd64"
	case "c00000b7":
		return "arm64"
	case "40000003":
		return "386"
	case "40000028":
		return "arm"
	}
	return a
}

// Name is the system call's name, or "" when the architecture's table does
// not have the number.
func Name(arch string, nr int) string {
	switch arch {
	case "amd64":
		return amd64Syscalls[nr]
	case "arm64":
		return arm64Syscalls[nr]
	}
	return ""
}

var containerID = regexp.MustCompile(`[0-9a-f]{64}`)

// ContainerID finds the container in the content of /proc/<pid>/cgroup:
// docker-<id>.scope under the systemd driver, /docker/<id> under cgroupfs,
// for cgroup v1 and v2.
func ContainerID(cgroup string) string {
	ids := containerID.FindAllString(cgroup, -1)
	if len(ids) == 0 {
		return ""
	}
	return ids[len(ids)-1]
}

// Scan reads kernel log records from r until it ends, and emits each
// seccomp denial with its container looked up under proc (the host's /proc).
// A read that reports EPIPE (records overwritten before they were read) is
// skipped, as /dev/kmsg readers must.
func Scan(ctx context.Context, r io.Reader, proc string, emit func(Denial)) error {
	buf := make([]byte, 16<<10)
	var rest []byte
	for ctx.Err() == nil {
		n, err := r.Read(buf)
		data := append(rest, buf[:n]...)
		for {
			i := strings.IndexByte(string(data), '\n')
			if i < 0 {
				break
			}
			if d, ok := Parse(string(data[:i])); ok {
				if b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(d.PID), "cgroup")); err == nil { // #nosec G304 -- a numeric pid under the configured /proc.
					d.Container = ContainerID(string(b))
				}
				emit(d)
			}
			data = data[i+1:]
		}
		rest = append(rest[:0], data[:min(len(data), 64<<10)]...)
		switch {
		case errors.Is(err, syscall.EPIPE):
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
	}
	return ctx.Err()
}

// Follow streams the denials logged from now on in kmsg (normally
// /dev/kmsg) as JSON lines to w, for processes in containers only.
func Follow(ctx context.Context, kmsg, proc string, w io.Writer) error {
	f, err := os.Open(kmsg) // #nosec G304 -- fixed device path.
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	go func() { <-ctx.Done(); _ = f.Close() }()
	enc := json.NewEncoder(w)
	var werr error
	err = Scan(ctx, f, proc, func(d Denial) {
		if d.Container != "" && werr == nil {
			werr = enc.Encode(d)
		}
	})
	if werr != nil {
		return werr
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}
