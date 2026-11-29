// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"

	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

// The background service that keeps a paired exit running: a launchd agent
// on macOS, a systemd user unit on Linux, a scheduled task at logon on
// Windows. Each runs "openbase exit run --service" as the user who paired
// the exit (no administrator rights), restarts it when it fails, and lets it
// stay stopped when it stops for good (deleted or paired elsewhere).
const (
	launchdLabel = "com.afterfault.openbase.exit"
	systemdUnit  = "openbase-exit.service"
	taskName     = "OpenBase home exit"
)

// Service describes the installed service for one platform.
type Service struct {
	OS   string   // runtime.GOOS
	Exe  string   // absolute path of the openbase binary
	Args []string // arguments after Exe
	Home string   // OPENBASE_HOME to pass on, "" for the default
	Log  string   // where the service writes its output (launchd, Windows)
}

// ServiceArgs are the arguments the service runs with.
func ServiceArgs(log string) []string { return []string{"exit", "run", "--service", "--log", log} }

// Unit is the systemd user unit.
func (s Service) Unit() string {
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=OpenBase home exit\nWants=network-online.target\nAfter=network-online.target\n\n[Service]\nType=simple\n")
	if s.Home != "" {
		fmt.Fprintf(&b, "Environment=%s\n", systemdQuote("OPENBASE_HOME="+s.Home, false))
	}
	exec := []string{systemdQuote(s.Exe, true)}
	for _, a := range s.Args {
		exec = append(exec, systemdQuote(a, true))
	}
	fmt.Fprintf(&b, "ExecStart=%s\nRestart=on-failure\nRestartSec=5\nNoNewPrivileges=yes\n\n[Install]\nWantedBy=default.target\n", strings.Join(exec, " "))
	return b.String()
}

// systemdQuote quotes one word of a unit file line: double quotes, with
// backslash, quote and the specifier character escaped, and in ExecStart
// (exec) the variable character too; Environment= does not expand variables.
func systemdQuote(s string, exec bool) string {
	pairs := []string{"\\", "\\\\", "\"", "\\\"", "%", "%%", "\n", " "}
	if exec {
		pairs = append(pairs, "$", "$$")
	}
	return "\"" + strings.NewReplacer(pairs...).Replace(s) + "\""
}

// Plist is the launchd agent.
func (s Service) Plist() string {
	var b bytes.Buffer
	esc := func(v string) string {
		var e bytes.Buffer
		_ = xml.EscapeText(&e, []byte(v))
		return e.String()
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + launchdLabel + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range append([]string{s.Exe}, s.Args...) {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", esc(a))
	}
	b.WriteString("\t</array>\n")
	if s.Home != "" {
		fmt.Fprintf(&b, "\t<key>EnvironmentVariables</key>\n\t<dict>\n\t\t<key>OPENBASE_HOME</key>\n\t\t<string>%s</string>\n\t</dict>\n", esc(s.Home))
	}
	// KeepAlive with SuccessfulExit false restarts a failed run; a run that
	// stopped for good exits 0 and stays stopped.
	fmt.Fprintf(&b, "\t<key>RunAtLoad</key>\n\t<true/>\n\t<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n\t<key>ThrottleInterval</key>\n\t<integer>10</integer>\n\t<key>ProcessType</key>\n\t<string>Background</string>\n\t<key>StandardOutPath</key>\n\t<string>%s</string>\n\t<key>StandardErrorPath</key>\n\t<string>%s</string>\n</dict>\n</plist>\n", esc(s.Log), esc(s.Log))
	return b.String()
}

// TaskXML is the Windows scheduled task: at the user's logon, restarted on
// failure, no time limit, not stopped on battery.
func (s Service) TaskXML(user string) string {
	esc := func(v string) string {
		var e bytes.Buffer
		_ = xml.EscapeText(&e, []byte(v))
		return e.String()
	}
	args := make([]string, len(s.Args))
	for i, a := range s.Args {
		args[i] = windowsQuote(a)
	}
	if s.Home != "" {
		// A scheduled task cannot set environment variables; the run reads
		// --home instead.
		args = append(args, "--home", windowsQuote(s.Home))
	}
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>Carries the browsing of OpenBase sessions that chose this machine as their home exit.</Description></RegistrationInfo>
  <Triggers><LogonTrigger><Enabled>true</Enabled><UserId>` + esc(user) + `</UserId></LogonTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>` + esc(user) + `</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Hidden>true</Hidden>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author"><Exec><Command>` + esc(s.Exe) + `</Command><Arguments>` + esc(strings.Join(args, " ")) + `</Arguments></Exec></Actions>
</Task>
`
}

// taskFile encodes task XML the way schtasks /XML reads it: UTF-16LE with a
// byte order mark (it refuses UTF-8, with or without one).
func taskFile(x string) []byte {
	u := utf16.Encode([]rune(x))
	b := make([]byte, 2, 2+2*len(u))
	b[0], b[1] = 0xff, 0xfe
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return b
}

// windowsQuote quotes one argument for the Windows command line parser.
func windowsQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		switch c {
		case '\\':
			slashes++
			continue
		case '"':
			b.WriteString(strings.Repeat("\\", slashes*2+1))
		default:
			b.WriteString(strings.Repeat("\\", slashes))
		}
		slashes = 0
		b.WriteRune(c)
	}
	b.WriteString(strings.Repeat("\\", slashes*2))
	b.WriteByte('"')
	return b.String()
}

// NewService describes the service for this machine and binary.
func NewService() (Service, error) {
	exe, err := os.Executable()
	if err != nil {
		return Service{}, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return Service{}, err
	}
	if strings.HasPrefix(exe, filepath.Clean(os.TempDir())+string(filepath.Separator)) {
		return Service{}, errors.New("exit: this openbase binary is in a temporary folder; install it first, then run openbase exit install from there")
	}
	d, err := Dir()
	if err != nil {
		return Service{}, err
	}
	log := filepath.Join(d, "exit.log")
	return Service{OS: runtime.GOOS, Exe: exe, Args: ServiceArgs(log), Home: os.Getenv("OPENBASE_HOME"), Log: log}, nil
}

// unitPath is where the service's definition goes.
func (s Service) unitPath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch s.OS {
	case "darwin":
		return filepath.Join(h, "Library", "LaunchAgents", launchdLabel+".plist"), nil
	case "linux":
		cfg, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(cfg, "systemd", "user", systemdUnit), nil
	case "windows":
		d, err := Dir()
		return filepath.Join(d, "task.xml"), err
	}
	return "", fmt.Errorf("exit: installing a service is not supported on %s; run openbase exit run instead", s.OS)
}

func run(ctx context.Context, tool string, args ...string) error {
	p, err := safeexec.Fixed(tool)
	if err != nil {
		return err
	}
	out, err := p.Command(ctx, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", tool, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Install writes the service's definition and starts it. It returns where
// the definition went.
func (s Service) Install(ctx context.Context) (string, error) {
	p, err := s.unitPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	switch s.OS {
	case "darwin":
		_ = run(ctx, "launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel))
		if err := safefile.WriteAtomic(p, []byte(s.Plist()), 0o644); err != nil {
			return "", err
		}
		return p, run(ctx, "launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), p)
	case "linux":
		if err := safefile.WriteAtomic(p, []byte(s.Unit()), 0o644); err != nil {
			return "", err
		}
		if err := run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return "", err
		}
		return p, run(ctx, "systemctl", "--user", "enable", "--now", systemdUnit)
	default: // windows
		user := os.Getenv("USERDOMAIN") + "\\" + os.Getenv("USERNAME")
		if os.Getenv("USERNAME") == "" {
			return "", errors.New("exit: cannot tell the current Windows user")
		}
		if err := safefile.WriteSecret(p, taskFile(s.TaskXML(user))); err != nil {
			return "", err
		}
		if err := run(ctx, "schtasks", "/Create", "/F", "/TN", taskName, "/XML", p); err != nil {
			return "", err
		}
		return p, run(ctx, "schtasks", "/Run", "/TN", taskName)
	}
}

// Uninstall stops the service and removes its definition.
func (s Service) Uninstall(ctx context.Context) error {
	p, err := s.unitPath()
	if err != nil {
		return err
	}
	switch s.OS {
	case "darwin":
		_ = run(ctx, "launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel))
	case "linux":
		_ = run(ctx, "systemctl", "--user", "disable", "--now", systemdUnit)
	default:
		_ = run(ctx, "schtasks", "/End", "/TN", taskName)
		if err := run(ctx, "schtasks", "/Delete", "/F", "/TN", taskName); err != nil && !strings.Contains(err.Error(), "cannot find") {
			return err
		}
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.OS == "linux" {
		_ = run(ctx, "systemctl", "--user", "daemon-reload")
	}
	return nil
}
