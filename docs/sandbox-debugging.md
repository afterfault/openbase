# Sandbox debugging

`OPENBASE_SANDBOX_DEBUG=true` makes the control plane report every system call
a session's seccomp profile refuses. Each one appears in that session's logs
and in the control plane's log, named and attributed to the process that made
it. Use it to find out why a page, extension or Chromium flag fails inside the
sandbox, and to tighten a profile without breaking sessions. It is a debugging
setting: leave it off in production.

## What you see

In `GET /v1/sessions/{id}/logs` (needs `browserSettings.logSession`, on by
default), a refused call is an entry with the method `OpenBase.sandboxDenied`:

```json
{"sessionId": "...", "pageId": 0, "method": "OpenBase.sandboxDenied", "timestamp": 1795681670179,
 "request": {"timestamp": 1795681670179, "rawBody": "...",
             "params": {"syscall": "syslog", "number": 103, "arch": "amd64", "action": "errno",
                        "comm": "perl", "exe": "/usr/bin/perl", "pid": 748897}}}
```

`action` is what the filter did: `errno` (the call failed with the rule's
errno, `EPERM` for the default action; the kernel's record does not carry the
value), `kill_process`,
`kill_thread`, `trap`, `trace` or `user_notif`. `pid` is the host's PID. A call
that an `SCMP_ACT_LOG` rule let run is logged as `OpenBase.sandboxAudited` with
`action: "log"` (see below). The control plane logs each one as `sandbox denied
a system call` (or `sandbox logged a system call`) with the same fields and the
`session_id`.

Expect `clone3` from `chromium` and `chrome_crashpad_handler` on every start:
the profile refuses `clone3` as Moby's default does, and glibc falls back to
`clone`, which the profile filters by namespace flags. Those entries are normal.

## Where it works

| Runtime | Denials reported | Why |
| --- | --- | --- |
| Docker with `runc` (the default) | Yes | The filter is loaded with `SECCOMP_FILTER_FLAG_LOG`, so the host kernel writes an audit record for each refusal |
| Docker with `runsc` (gVisor) or kata | No, warns at start | gVisor's own kernel answers the calls, and kata's run in a VM; neither reaches the host's log |
| Kubernetes, Modal | No, warns at start | The control plane cannot read the nodes' kernel logs |

With `runc`, the Docker runtime adds `"flags": ["SECCOMP_FILTER_FLAG_LOG"]` to
the configured profile (`OPENBASE_SECCOMP_PROFILE`) for every session, and each
replica starts one reader container, `openbase-seccomp-log-<hash>`, from the
browser image (`openbase-agent seccomp-log`). The reader runs as root with only
`CAP_SYSLOG`, no network, a read-only root, the host PID namespace and
`/dev/kmsg` read-only. It follows the kernel log from the moment it starts and
looks up each record's process in `/proc/<pid>/cgroup` to find its container.
The control plane keeps only containers that are its own session sandboxes on
its session network, and each replica logs only the sessions it runs. Records
from other containers on the host are dropped without being logged. The reader
is removed when the control plane stops, and restarted after 5 s if it exits.

Requirements and limits:

- The kernel must print audit records to its log: no `auditd` consuming them
  (with `auditd` they go to `/var/log/audit/audit.log` as `type=SECCOMP`), not
  booted with `audit=0`, and `errno` listed in
  `/proc/sys/kernel/seccomp/actions_logged` (the default).
- The kernel rate-limits these messages, so a burst of thousands can lose
  some. Each record is one kernel log line.
- A process that exits within a few milliseconds of its refused call can be
  gone before its cgroup is read; such a record is dropped.

## gVisor

gVisor does not report to the host kernel. To see what a gVisor sandbox
refuses or does not implement, use runsc's own logs. On a host you control,
add debug flags to the runtime's entry in `/etc/docker/daemon.json` and
restart Docker:

```json
{"runtimes": {"runsc": {"path": "/usr/local/bin/runsc",
  "runtimeArgs": ["--debug", "--debug-log=/var/log/runsc/", "--strace"]}}}
```

Unimplemented calls appear in the boot log as `Unsupported syscall`. `--strace`
logs every call and slows the sandbox down a lot, so turn it on only while
reproducing. Kubernetes nodes take the same flags in the containerd runsc
config (`runsc.toml`). OpenBase does not parse these logs.

## Tightening a profile

Denials show what the profile already refuses. To remove calls it allows,
test the candidate profile before it refuses anything:

1. Copy `images/browser/seccomp-chromium.json` and move the calls you want to
   drop from their `SCMP_ACT_ALLOW` rule into a new rule with
   `"action": "SCMP_ACT_LOG"`.
2. Point `OPENBASE_SECCOMP_PROFILE` at the copy, set `OPENBASE_SANDBOX_DEBUG=true`
   and restart the control plane.
3. Run your real workload, or the conformance suite
   (`scripts/conformance-local.sh`), and collect the `OpenBase.sandboxAudited`
   entries from the session logs (or the control plane's `sandbox logged a system
   call` lines). Each one is a call Chromium or the agent still makes.
4. Leave out of the final profile only calls that never appeared. Delete their
   `SCMP_ACT_LOG` rule so the default action (`SCMP_ACT_ERRNO`) refuses them.
   Run the workload again: there should be no new `OpenBase.sandboxDenied`
   entries other than `clone3`, and `chrome://sandbox` should still report
   every layer (see [browser-image.md](browser-image.md)).

Keep a call that appears only on some pages or features, such as WebGL, media,
printing or downloads: refusing it breaks those pages, not every page. Test with
`OPENBASE_BROWSER_SOFTWARE_WEBGL`, extensions and the headless image too if you
use them.
