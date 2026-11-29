// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package cihostprep tests scripts/ci-host-prep.sh, which has no Go code.
package cihostprep

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The stubs answer like docker and gh would on a runner host with these
// leftovers, and log every removal.
const dockerStub = `#!/usr/bin/env bash
echo "docker $*" >> "$STUB_LOG"
case "$1 $2" in
"ps -a" | "ps -aq")
	case "$*" in
	*network=openbase-x-it-2*) echo fixture ;;
	*network=*) ;;
	*--format*) printf '%s\n' openbase-evals-ci-46121373479 openbase-evals-ci-46200000000 myapp-ci-46121373479 openbase-prod openbase-conformance-ci-46100000001-2 ;;
	*-aq*) echo "c-${4#label=*=}" ;;
	esac ;;
"volume ls")
	case "$*" in
	*--format*) echo openbase-evals-ci-46121373479 ;;
	*) echo "v-${5#label=*=}" ;;
	esac ;;
"network ls")
	case "$*" in
	*openbase.managed*) printf '%s\n' id-old id-busy id-new id-shared ;;
	*openbase.test*) printf '%s\n' tn-old tn-busy tn-new ;;
	*com.docker.compose.project*--format*) echo openbase-ci-examples-46100000002 ;;
	*--format*) printf '%s\n' bridge openbase-sessions-evals-ci-46121373479 openbase-sessions-evals-ci-46300000000 openbase-sessions-prod ;;
	*) echo "n-${5#label=*=}" ;;
	esac ;;
"network inspect")
	case "$*" in
	*tn-*)
		# Test networks: unused and old, old with a stopped fixture on it,
		# and just made.
		printf '%s\n' "openbase-x-it-1 1577934245" "openbase-x-it-2 1577934245" "openbase-x-it-3 $(date +%s)"
		exit 0 ;;
	esac
	# Session networks: unused and old, in use, just made, and an
	# installation's own network.
	printf '%s\n' \
		"openbase-a-1-s1 1577934245 0 openbase-a-1" \
		"openbase-a-1-s2 1577934245 1 openbase-a-1" \
		"openbase-a-1-s3 $(date +%s) 0 openbase-a-1" \
		"openbase-a-1 1577934245 0 openbase-a-1" ;;
esac
exit 0
`

const ghStub = `#!/usr/bin/env bash
[ -z "$GH_FAIL" ] || exit 1
case "$2" in
*/46121373479 | */46100000001 | */46100000002) echo completed ;;
*/46200000000) echo in_progress ;;
*) exit 1 ;;
esac
`

func run(t *testing.T, env ...string) (out, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on Linux runner hosts")
	}
	bin := t.TempDir()
	for name, body := range map[string]string{"docker": dockerStub, "gh": ghStub} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil { //nolint:forbidigo // a test stub
			t.Fatal(err)
		}
	}
	logFile := filepath.Join(t.TempDir(), "log")
	cmd := exec.Command("bash", "../ci-host-prep.sh", "sweep") //nolint:forbidigo // runs the script under test
	cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin", "STUB_LOG="+logFile,
		"GITHUB_REPOSITORY=afterfault/openbase", "GITHUB_RUN_ID=46300000000")
	cmd.Env = append(cmd.Env, env...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sweep: %v\n%s", err, b)
	}
	l, _ := os.ReadFile(logFile)
	return string(b), string(l)
}

func removed(log string) []string {
	var out []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, " rm") {
			out = append(out, line)
		}
	}
	return out
}

func TestSweepRemovesOnlyCompletedRunsProjects(t *testing.T) {
	out, log := run(t)
	rm := strings.Join(removed(log), "\n")
	for _, want := range []string{
		"docker rm -f c-openbase-evals-ci-46121373479",
		"docker volume rm -f v-openbase-evals-ci-46121373479",
		"docker network rm n-openbase-evals-ci-46121373479",
		"docker rm -f c-openbase-conformance-ci-46100000001-2",
		"docker network rm n-openbase-ci-examples-46100000002",
		"docker network rm openbase-sessions-evals-ci-46121373479",
		"docker network rm openbase-a-1-s1",
		"docker network rm openbase-x-it-1",
	} {
		if !strings.Contains(rm, want) {
			t.Errorf("missing %q in removals:\n%s\noutput:\n%s", want, rm, out)
		}
	}
	for _, never := range []string{
		"46200000000", // still in progress
		"46300000000", // the current run
		"myapp-",      // not an OpenBase project
		"prod",        // not a CI project
		"bridge",
		"openbase-a-1-s2", // a sandbox still uses it
		"openbase-a-1-s3", // just made
		"rm openbase-a-1\n",
		"openbase-x-it-2", // a stopped fixture is on it
		"openbase-x-it-3", // just made
	} {
		if strings.Contains(rm, never) {
			t.Errorf("removed %q:\n%s", never, rm)
		}
	}
	if !strings.Contains(out, "kept openbase-evals-ci-46200000000: run 46200000000 is in_progress") {
		t.Errorf("output does not say why the in-progress project was kept:\n%s", out)
	}
}

func TestSweepDryRunRemovesNothing(t *testing.T) {
	out, log := run(t, "CI_SWEEP_DRY_RUN=1")
	if rm := removed(log); len(rm) != 0 {
		t.Fatalf("dry run removed: %v", rm)
	}
	if !strings.Contains(out, "would remove openbase-evals-ci-46121373479") || !strings.Contains(out, "would remove session network openbase-a-1-s1") {
		t.Fatalf("dry run output:\n%s", out)
	}
}

func TestSweepKeepsEverythingWhenStatusIsUnknown(t *testing.T) {
	// gh fails for every run: no token, no network. Only the unused session
	// and test networks go, which need no run status.
	out, log := run(t, "GH_FAIL=1")
	if rm := removed(log); len(rm) != 2 || rm[0] != "docker network rm openbase-a-1-s1" || rm[1] != "docker network rm openbase-x-it-1" {
		t.Fatalf("removed with no run status: %v", rm)
	}
	if !strings.Contains(out, "could not read the status of run 46121373479") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestSweepSkipsOutsideActions(t *testing.T) {
	out, log := run(t, "GITHUB_RUN_ID=")
	if rm := removed(log); len(rm) != 0 || !strings.Contains(out, "sweep skipped") {
		t.Fatalf("removed %v, output:\n%s", rm, out)
	}
}
