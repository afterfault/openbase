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
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/afterfault/openbase/internal/contract"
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
	Op         string `json:"op"`
	MAC        string `json:"mac"`
	IP         string `json:"ip"`
	Prefix     int    `json:"prefix"`
	Gateway    string `json:"gw"`
	GatewayMAC string `json:"gwMac"`
	UnixNanos  int64  `json:"unixNanos"`
	Session    string `json:"session"`
	// claim: the warm agent's pool token and the claim to post to it.
	Token string          `json:"token"`
	Claim json.RawMessage `json:"claim"`
}

type reply struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
	Ready       bool   `json:"ready"`
	Claimed     bool   `json:"claimed,omitempty"`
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
	// poolTok is the warm agent's initial bearer token, used to prime a
	// keep-alive loopback TCP socket right before snapshotting.
	poolTok string
	// warmAgentMu guards a pre-connected loopback TCP socket to openbase-agent
	// so the post-restore claim avoids net/http client setup and TCP handshake.
	warmAgentMu   sync.Mutex
	warmAgentConn net.Conn
	agentHTTP     = &http.Client{
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     0,
		},
		Timeout: 10 * time.Second,
	}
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
		poolTok = a.Token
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
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	for {
		resp, err := agentHTTP.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				primeAgentConn()
				ready.Store(true)
				logf("CHROMIUM_READY")
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func primeAgentConn() {
	c, err := (&net.Dialer{Timeout: time.Second}).DialContext(context.Background(), "tcp", "127.0.0.1:9223")
	if err != nil {
		return
	}
	// Complete one keep-alive request so openbase-agent moves the socket from
	// ReadHeaderTimeout (5 s) to IdleTimeout (30 s, monotonic).
	if poolTok != "" {
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		req := "GET /healthz HTTP/1.1\r\nHost: 127.0.0.1:9223\r\nAuthorization: Bearer " + poolTok + "\r\nConnection: keep-alive\r\n\r\n"
		var buf [512]byte
		if _, err := c.Write([]byte(req)); err != nil {
			_ = c.Close()
			return
		}
		if n, err := c.Read(buf[:]); err != nil || !bytes.Contains(buf[:n], []byte(" 200 ")) {
			_ = c.Close()
			return
		}
		_ = c.SetDeadline(time.Time{})
	}
	warmAgentMu.Lock()
	old := warmAgentConn
	warmAgentConn = c
	warmAgentMu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

func takeAgentConn() net.Conn {
	warmAgentMu.Lock()
	c := warmAgentConn
	warmAgentConn = nil
	warmAgentMu.Unlock()
	return c
}

// postClaimFast posts claim over a pre-connected raw TCP socket so a restored
// clone skips net/http client setup and loopback TCP handshake. Returns (done,
// err): when done is false, the caller falls back to agentHTTP retries.
func postClaimFast(ctx context.Context, token string, claim json.RawMessage) (bool, error) {
	c := takeAgentConn()
	if c == nil {
		return false, nil
	}
	defer c.Close() //nolint:errcheck // one-shot fast claim socket
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	var req bytes.Buffer
	req.Grow(256 + len(claim))
	req.WriteString("POST ")
	req.WriteString(contract.AgentPathClaim)
	req.WriteString(" HTTP/1.1\r\nHost: 127.0.0.1:9223\r\nAuthorization: Bearer ")
	req.WriteString(token)
	req.WriteString("\r\nContent-Type: application/json\r\nContent-Length: ")
	req.WriteString(strconv.Itoa(len(claim)))
	req.WriteString("\r\nConnection: close\r\n\r\n")
	req.Write(claim)
	if _, err := c.Write(req.Bytes()); err != nil {
		return false, nil
	}
	var buf [512]byte
	n, err := c.Read(buf[:])
	if n == 0 {
		// An idle keep-alive socket closed by the server before reading the
		// request returns immediate EOF/ECONNRESET; safe to fall back. A
		// deadline timeout means the server may already have processed claim.
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return true, err
		}
		return false, nil
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return true, err
	}
	line, _, _ := bytes.Cut(buf[:n], []byte("\r\n"))
	if bytes.Contains(line, []byte(" 200 ")) {
		return true, nil
	}
	if bytes.Contains(line, []byte(" 503 ")) {
		return false, nil
	}
	return true, fmt.Errorf("HTTP %s", bytes.TrimSpace(line))
}

func postClaim(ctx context.Context, token string, claim json.RawMessage) error {
	if done, err := postClaimFast(ctx, token, claim); done {
		return err
	}
	var last error
	for wait := time.Millisecond; ; wait = min(wait*2, 50*time.Millisecond) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:9223"+contract.AgentPathClaim, bytes.NewReader(claim))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := agentHTTP.Do(req)
		if err == nil {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
			if resp.StatusCode != http.StatusServiceUnavailable {
				return last
			}
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last: %w)", ctx.Err(), last)
		case <-time.After(wait):
		}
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
	handleConn(f)
}

func handleConn(f *os.File) {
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
		case "eth0down":
			primeAgentConn()
			if s, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0); err == nil {
				if err := setFlags(s, "eth0", false); err != nil {
					rep = reply{Error: err.Error()}
				}
				_ = unix.Close(s)
			} else {
				rep = reply{Error: err.Error()}
			}
		case "claim":
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			err := postClaim(ctx, req.Token, req.Claim)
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
			if err := doIdentityAndClaim(req); err != nil {
				rep = reply{Error: err.Error()}
				break
			}
			rep.Claimed = len(req.Claim) > 0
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

func writeSessionFile(session string) {
	fd, err := unix.Open("/run/openbase-session", unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return
	}
	_, _ = unix.Write(fd, []byte(session))
	_ = unix.Close(fd)
}

func doIdentityAndClaim(req request) error {
	if req.UnixNanos > 0 {
		ts := unix.NsecToTimespec(req.UnixNanos)
		if err := unix.ClockSettime(unix.CLOCK_REALTIME, &ts); err != nil {
			return fmt.Errorf("clock: %w", err)
		}
	}
	// Claim the warm agent over loopback BEFORE bringing eth0 up: bringing eth0
	// up emits netlink route/link events that wake Chromium's NetworkService and
	// fault in ~1,500 extra pages if it runs while claim is in flight.
	if len(req.Claim) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err := postClaim(ctx, req.Token, req.Claim)
		cancel()
		if err != nil {
			return fmt.Errorf("claim: %w", err)
		}
	}
	if req.Session != "" {
		writeSessionFile(req.Session)
	}
	return configureNet(req)
}

// configureNet gives a restored clone its own MAC, address, default route and gateway ARP.
func configureNet(req request) error {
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
	if req.GatewayMAC != "" {
		if gwMAC, err := net.ParseMAC(req.GatewayMAC); err == nil && len(gwMAC) == 6 {
			var ar arpreq
			ar.PA.Family = unix.AF_INET
			copy(ar.PA.Addr[:], gw)
			ar.HA.Family = unix.ARPHRD_ETHER
			copy(ar.HA.Data[:], gwMAC)
			ar.Flags = 0x02 // ATF_COM (completed entry)
			copy(ar.Dev[:], "eth0")
			_ = ioctl(s, unix.SIOCSARP, unsafe.Pointer(&ar)) //nolint:gosec // SIOCSARP takes struct arpreq pointer
		}
	}
	return nil
}

type arpreq struct {
	PA    unix.RawSockaddrInet4
	HA    sockaddrRaw
	Flags int32
	Net   unix.RawSockaddrInet4
	Dev   [16]byte
}

type sockaddrRaw struct {
	Family uint16
	Data   [14]byte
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
		if r.Flags&unix.IFF_UP == 0 {
			return nil
		}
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
