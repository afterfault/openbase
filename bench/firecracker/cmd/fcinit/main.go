// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

// Command fcinit is PID 1 of the Firecracker spike's guest: it mounts the
// kernel filesystems, starts the OpenBase agent as a warm-pool agent (which
// launches Chromium), optionally a co-located app server, and answers the
// host on vsock port 52 to give a restored clone its own MAC, address and
// clock (docs/runtimes/firecracker.md).
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime/firecracker"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

type initConfig struct {
	Agent *struct {
		SessionID  string          `json:"sessionId"`
		Token      string          `json:"token"`
		ControlURL string          `json:"controlUrl"`
		Config     json.RawMessage `json:"config"`
	} `json:"agent"`
	App *struct {
		Addr string `json:"addr"`
	} `json:"app"`
}

type request struct {
	Op        string `json:"op"`
	MAC       string `json:"mac"`
	IP        string `json:"ip"`
	Prefix    int    `json:"prefix"`
	Gateway   string `json:"gw"`
	UnixNanos int64  `json:"unixNanos"`
	Session   string `json:"session"`
	// claim: the warm agent's pool token and the claim to post to it.
	Token string          `json:"token"`
	Claim json.RawMessage `json:"claim"`
}

type reply struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
	Ready       bool   `json:"ready"`
	BeforeNanos int64  `json:"beforeNanos,omitempty"`
	AfterNanos  int64  `json:"afterNanos,omitempty"`
	Rand        string `json:"rand,omitempty"`
	BootID      string `json:"bootId,omitempty"`
	TookMicros  int64  `json:"tookMicros,omitempty"`
	Log         string `json:"log,omitempty"`
}

const uid = 10001

var (
	ready   atomic.Bool
	console *os.File
	started = time.Now()
)

func logf(format string, a ...any) {
	if console != nil {
		_, _ = fmt.Fprintf(console, "fcinit %6dms "+format+"\n", append([]any{time.Since(started).Milliseconds()}, a...)...)
	}
}

func main() {
	mounts()
	if f, err := os.OpenFile("/dev/console", os.O_WRONLY, 0); err == nil { //nolint:forbidigo // opens the console device; creates and replaces nothing
		console = f
	}
	_ = unix.Sethostname([]byte("openbase"))
	if err := linkUp("lo"); err != nil {
		logf("lo: %v", err)
	}
	var cfg initConfig
	if b, err := os.ReadFile("/etc/fcspike/init.json"); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			logf("init.json: %v", err)
		}
	}
	go reap()
	go serveVsock()
	if cfg.App != nil {
		start("app", []string{"/usr/local/bin/fcapp", "-addr", cfg.App.Addr}, nil, "")
	}
	if a := cfg.Agent; a != nil {
		env := []string{"PATH=/usr/lib/chromium:/usr/local/bin:/usr/bin:/bin", "HOME=/tmp",
			"OPENBASE_SESSION_ID=" + a.SessionID, "OPENBASE_CONTROL_URL=" + a.ControlURL,
			"OPENBASE_SESSION_CONFIG=" + string(a.Config)}
		start("agent", []string{"/usr/local/bin/openbase-agent", "--token-stdin"}, env, a.Token)
		go waitHealthy("http://127.0.0.1:9223/healthz", a.Token)
	}
	select {}
}

func mounts() {
	for _, m := range []struct{ src, dst, fs, data string }{
		{"proc", "/proc", "proc", ""}, {"sysfs", "/sys", "sysfs", ""}, {"devtmpfs", "/dev", "devtmpfs", ""},
		{"devpts", "/dev/pts", "devpts", "mode=0620,ptmxmode=0666"}, {"tmpfs", "/dev/shm", "tmpfs", "mode=1777"},
		{"tmpfs", "/tmp", "tmpfs", "mode=1777"}, {"tmpfs", "/run", "tmpfs", "mode=0755"},
		{"tmpfs", "/home/openbase", "tmpfs", "mode=0700,uid=10001,gid=10001"},
	} {
		_ = os.MkdirAll(m.dst, 0o755) //nolint:gosec // mount points every guest user traverses
		if err := unix.Mount(m.src, m.dst, m.fs, unix.MS_NOSUID, m.data); err != nil && !errors.Is(err, unix.EBUSY) {
			logf("mount %s: %v", m.dst, err)
		}
	}
}

func start(name string, argv, env []string, stdin string) {
	logPath := "/run/" + name + ".log"
	_ = os.Remove(logPath)
	out, err := safefile.CreateFile(logPath, 0o644)
	if err != nil {
		logf("%s log: %v", name, err)
		return
	}
	_ = out.Chown(uid, uid)
	prog, err := safeexec.Abs(argv[0])
	if err != nil {
		logf("%s: %v", name, err)
		return
	}
	cmd := prog.Command(context.Background(), argv[1:]...)
	cmd.Env = env
	cmd.Dir = "/tmp"
	cmd.Stdout, cmd.Stderr = out, out
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}, Setsid: true}
	if err := cmd.Start(); err != nil {
		logf("%s: %v", name, err)
		return
	}
	logf("%s started pid %d", name, cmd.Process.Pid)
}

func waitHealthy(url, token string) {
	c := &http.Client{Timeout: time.Second}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	for {
		resp, err := c.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				ready.Store(true)
				logf("CHROMIUM_READY")
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func reap() {
	ch := make(chan os.Signal, 16)
	signal.Notify(ch, unix.SIGCHLD)
	for range ch {
		for {
			var ws unix.WaitStatus
			pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
			if pid <= 0 || err != nil {
				break
			}
		}
	}
}

func serveVsock() {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: 52})
	}
	if err == nil {
		err = unix.Listen(fd, 64)
	}
	if err != nil {
		logf("vsock: %v", err)
		return
	}
	for {
		nfd, _, err := unix.Accept4(fd, unix.SOCK_CLOEXEC)
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
				continue
			}
			logf("vsock accept: %v", err)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		go handle(os.NewFile(uintptr(nfd), "vsock"))
	}
}

func handle(f *os.File) {
	defer f.Close() //nolint:errcheck // one request
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil {
		return
	}
	var req request
	rep := reply{OK: true}
	if err := json.Unmarshal(line, &req); err != nil {
		rep = reply{Error: "bad request"}
	} else {
		switch req.Op {
		case "status":
		case "claim":
			// The host claims the warm agent here, before the clone's tap
			// joins the bridge: by the time any network can reach the agent,
			// it refuses the pool token every clone shares.
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			err := firecracker.AgentPost(ctx, "http://127.0.0.1:9223", req.Token, contract.AgentPathClaim, req.Claim)
			cancel()
			if err != nil {
				rep = reply{Error: err.Error()}
			}
		case "rand":
			rep.Rand = randHex()
		case "log":
			b, _ := os.ReadFile("/run/agent.log")
			if len(b) > 8192 {
				b = b[len(b)-8192:]
			}
			rep.Log = string(b)
		case "identity":
			t0 := time.Now()
			rep.BeforeNanos = t0.UnixNano()
			if err := identity(req); err != nil {
				rep = reply{Error: err.Error()}
				break
			}
			rep.AfterNanos = time.Now().UnixNano()
			rep.TookMicros = time.Since(t0).Microseconds()
			rep.Rand = randHex()
			b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
			rep.BootID = strings.TrimSpace(string(b))
		default:
			rep = reply{Error: "unknown op"}
		}
	}
	rep.Ready = ready.Load()
	b, _ := json.Marshal(rep)
	_, _ = f.Write(append(b, '\n'))
}

func randHex() string {
	b := make([]byte, 16)
	_, _ = unix.Getrandom(b, 0)
	return hex.EncodeToString(b)
}

// identity gives a restored clone its own clock, MAC and address.
func identity(req request) error {
	if req.UnixNanos > 0 {
		ts := unix.NsecToTimespec(req.UnixNanos)
		if err := unix.ClockSettime(unix.CLOCK_REALTIME, &ts); err != nil {
			return fmt.Errorf("clock: %w", err)
		}
	}
	if req.Session != "" {
		_ = safefile.WriteAtomic("/run/openbase-session", []byte(req.Session), 0o644)
	}
	if req.IP == "" {
		return nil
	}
	mac, err := net.ParseMAC(req.MAC)
	if err != nil || len(mac) != 6 {
		return errors.New("bad mac")
	}
	ip, gw := net.ParseIP(req.IP).To4(), net.ParseIP(req.Gateway).To4()
	if ip == nil || gw == nil || req.Prefix < 1 || req.Prefix > 30 {
		return errors.New("bad address")
	}
	s, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(s) //nolint:errcheck // ioctl socket
	if err := setFlags(s, "eth0", false); err != nil {
		return fmt.Errorf("down: %w", err)
	}
	var hw ifreqHW
	copy(hw.Name[:], "eth0")
	hw.Family = unix.ARPHRD_ETHER
	copy(hw.Data[:], mac)
	if err := ioctl(s, unix.SIOCSIFHWADDR, unsafe.Pointer(&hw)); err != nil { //nolint:gosec // the ioctl takes a pointer to its request struct
		return fmt.Errorf("mac: %w", err)
	}
	mask := net.CIDRMask(req.Prefix, 32)
	for _, a := range []struct {
		req  uint
		addr []byte
	}{{unix.SIOCSIFADDR, ip}, {unix.SIOCSIFNETMASK, mask}} {
		var r ifreqAddr
		copy(r.Name[:], "eth0")
		r.Addr.Family = unix.AF_INET
		copy(r.Addr.Addr[:], a.addr)
		if err := ioctl(s, a.req, unsafe.Pointer(&r)); err != nil { //nolint:gosec // the ioctl takes a pointer to its request struct
			return fmt.Errorf("address: %w", err)
		}
	}
	if err := setFlags(s, "eth0", true); err != nil {
		return fmt.Errorf("up: %w", err)
	}
	var rt rtentry
	rt.Dst.Family, rt.Genmask.Family, rt.Gateway.Family = unix.AF_INET, unix.AF_INET, unix.AF_INET
	copy(rt.Gateway.Addr[:], gw)
	rt.Flags = unix.RTF_UP | unix.RTF_GATEWAY
	if err := ioctl(s, unix.SIOCADDRT, unsafe.Pointer(&rt)); err != nil && !errors.Is(err, unix.EEXIST) { //nolint:gosec // the ioctl takes a pointer to its request struct
		return fmt.Errorf("route: %w", err)
	}
	return nil
}

type ifreqFlags struct {
	Name  [16]byte
	Flags uint16
	_     [22]byte
}

type ifreqAddr struct {
	Name [16]byte
	Addr unix.RawSockaddrInet4
	_    [8]byte
}

type ifreqHW struct {
	Name   [16]byte
	Family uint16
	Data   [14]byte
	_      [8]byte
}

// rtentry is struct rtentry on 64-bit Linux.
type rtentry struct {
	pad1                  uint64
	Dst, Gateway, Genmask unix.RawSockaddrInet4
	Flags                 uint16
	pad2                  int16
	_                     [4]byte
	pad3                  uint64
	pad4                  uintptr
	Metric                int16
	_                     [6]byte
	Dev                   uintptr
	MTU, Window           uint64
	IRTT                  uint16
	_                     [6]byte
}

func ioctl(fd int, req uint, arg unsafe.Pointer) error {
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(arg))
	if e != 0 {
		return e
	}
	return nil
}

func setFlags(s int, name string, up bool) error {
	var r ifreqFlags
	copy(r.Name[:], name)
	if err := ioctl(s, unix.SIOCGIFFLAGS, unsafe.Pointer(&r)); err != nil { //nolint:gosec // the ioctl takes a pointer to its request struct
		return err
	}
	if up {
		r.Flags |= unix.IFF_UP | unix.IFF_RUNNING
	} else {
		r.Flags &^= unix.IFF_UP
	}
	return ioctl(s, unix.SIOCSIFFLAGS, unsafe.Pointer(&r)) //nolint:gosec // the ioctl takes a pointer to its request struct
}

func linkUp(name string) error {
	s, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(s) //nolint:errcheck // ioctl socket
	return setFlags(s, name, true)
}
