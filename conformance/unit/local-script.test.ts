// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { spawn, spawnSync } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, test, vi } from "vitest";

// Each test runs the script through bash with fake tools; on a busy shared
// runner that alone can outlast the 5 s default.
vi.setConfig({ testTimeout: 30_000 });

const localScript = new URL(
  "../../scripts/conformance-local.sh",
  import.meta.url,
);

const defaultSuite = [
  '[[ "$CONFORMANCE_API_KEY" == ob_ci_* && "$CONFORMANCE_API_KEY_B" == second-test-credential ]] || exit 99',
  "exit 42",
].join("\n");

type Options = {
  compose?: boolean;
  omit?: string;
  failUp?: boolean;
  env?: Record<string, string>;
  suite?: string;
  publishInternal?: boolean;
  networkExists?: boolean;
  args?: string[];
};

function setup({
  compose = true,
  omit,
  failUp = false,
  env = {},
  suite = defaultSuite,
  publishInternal = false,
  networkExists = false,
}: Options) {
  const dir = mkdtempSync(join(tmpdir(), "openbase-conformance-"));
  const bin = join(dir, "bin");
  const commands = join(dir, "commands");
  const script = join(dir, "scripts", "conformance-local.sh");
  {
    for (const folder of [
      bin,
      join(dir, "scripts"),
      join(dir, "conformance"),
      join(dir, "deploy", "compose"),
    ]) {
      mkdirSync(folder, { recursive: true });
    }
    writeFileSync(commands, "");
    copyFileSync(localScript, script);
    if (compose)
      writeFileSync(join(dir, "deploy", "compose", "docker-compose.yml"), "");
    for (const tool of [
      "dirname",
      "mktemp",
      "rm",
      "setsid",
      "timeout",
      "sleep",
      "sort",
      "touch",
    ])
      symlinkSync(`/usr/bin/${tool}`, join(bin, tool));
    if (omit !== "node") symlinkSync(process.execPath, join(bin, "node"));
    const fake = (command: string, body: string) => {
      if (command === omit) return;
      const file = join(bin, command);
      writeFileSync(file, `#!/bin/bash\n${body}\n`);
      chmodSync(file, 0o755);
    };
    fake(
      "docker",
      [
        'echo "docker $*" >> "$COMMAND_LOG"',
        'case " $* " in',
        '  *" image inspect "*) exit 1 ;;',
        // The session network exists once the stack is up (the control
        // plane creates it), or before the run when NETWORK_EXISTS=1.
        '  *" network inspect "*) [[ "$NETWORK_EXISTS" == 1 || -f "$COMMAND_LOG.net" ]] || exit 1 ;;',
        '  *" network rm "*) rm -f "$COMMAND_LOG.net" ;;',
        '  *" config "*) echo "{\\"services\\":{\\"openbase\\":{\\"ports\\":[{\\"host_ip\\":\\"127.0.0.1\\",\\"published\\":\\"$OPENBASE_PORT\\",\\"target\\":8080}$EXTRA_PORT]}}}" ;;',
        '  *" up "*) [[ "$FAIL_UP" == 0 ]] || exit 17; touch "$COMMAND_LOG.net" ;;',
        '  *" projects create "*) echo second-project ;;',
        '  *" keys create "*) echo second-test-credential ;;',
        // A sandbox-debug log reader and a function volume a killed control
        // plane left on the session network.
        '  *" ps -aq "*"label=openbase.seccomp_log"*) echo reader-1 ;;',
        '  *" volume ls -q --filter label=openbase.network="*) echo fn-volume-1 ;;',
        "esac",
      ].join("\n"),
    );
    fake("make", 'echo "make $*" >> "$COMMAND_LOG"');
    // The hostile-neighbour checks; HOSTILE_EXIT=1 makes them find a leak.
    fake(
      "go",
      [
        'echo "go $* project=$OPENBASE_HOSTILE_PROJECT" >> "$COMMAND_LOG"',
        '[[ -n "$OPENBASE_HOSTILE_KEY" && "$OPENBASE_HOSTILE_KEY_B" == second-test-credential ]] || exit 98',
        'exit "${HOSTILE_EXIT:-0}"',
      ].join("\n"),
    );
    fake("bun", 'echo "bun $*" >> "$COMMAND_LOG"');
    fake(
      "bunx",
      [
        'echo "bunx $* url=$CONFORMANCE_BASE_URL network=$OPENBASE_SESSION_NETWORK" >> "$COMMAND_LOG"',
        suite,
      ].join("\n"),
    );
  }
  const spawnEnv = {
    PATH: bin,
    TMPDIR: dir,
    COMMAND_LOG: commands,
    SUITE_CHILD: join(dir, "suite-child"),
    OPENBASE_CI_TAG: "conformance-unit",
    FAIL_UP: failUp ? "1" : "0",
    NETWORK_EXISTS: networkExists ? "1" : "0",
    EXTRA_PORT: publishInternal
      ? ',{"host_ip":"127.0.0.1","published":"18081","target":8081}'
      : "",
    ...env,
  };
  const readLog = () =>
    readFileSync(commands, "utf8").replaceAll(dir, "<temp>");
  const cleanup = () => rmSync(dir, { recursive: true, force: true });
  return { dir, script, spawnEnv, readLog, cleanup };
}

function run(options: Options = {}) {
  const { script, spawnEnv, readLog, cleanup, dir } = setup(options);
  try {
    const result = spawnSync("/bin/bash", [script, ...(options.args ?? [])], {
      encoding: "utf8",
      timeout: 20_000,
      env: spawnEnv,
    });
    const child = join(dir, "suite-child");
    const childPid = existsSync(child)
      ? Number(readFileSync(child, "utf8"))
      : undefined;
    return { result, log: readLog(), childPid };
  } finally {
    cleanup();
  }
}

// A suite that starts a long-lived child process and records its PID, to
// check the whole process group is stopped.
const hangingSuite = ['sleep 60 & echo $! > "$SUITE_CHILD"', "wait"].join("\n");

function alive(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

async function gone(pid: number) {
  for (let i = 0; i < 40 && alive(pid); i++)
    await new Promise((resolve) => setTimeout(resolve, 50));
  return !alive(pid);
}

test.each([
  "docker",
  "bun",
  "node",
  "go",
])("fails fast when %s is missing", (tool) => {
  const { result, log } = run({ omit: tool });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain(`required command '${tool}'`);
  expect(log).toBe("");
});

test("fails before Docker when the compose file is missing", () => {
  const { result, log } = run({ compose: false });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain("compose file does not exist");
  expect(log).toBe("");
});

test("tears down and preserves the suite exit code without printing credentials", () => {
  const { result, log } = run();
  expect(result.status).toBe(42);
  expect(log).toMatch(
    /make image BROWSER_IMAGE=openbase\/browser:conformance-unit/,
  );
  expect(log).toMatch(
    /make image-server SERVER_IMAGE=openbase\/openbase:conformance-unit/,
  );
  expect(log).toMatch(
    /--wait[\s\S]*projects create[\s\S]*keys create[\s\S]*go test -tags integration -count=1 -run \^TestHostileNeighbourStack\$ -v \.\/cmd\/openbase project=openbase-conformance-conformance-unit[\s\S]*bunx vitest run[\s\S]*down -v --remove-orphans/,
  );
  expect(log).toContain("docker image rm openbase/openbase:conformance-unit");
  expect(log).toContain("docker image rm openbase/browser:conformance-unit");
  expect(result.stdout + result.stderr + log).not.toMatch(
    /second-test-credential|ob_ci_/,
  );
});

test("removes the sessions on its own network before compose down", () => {
  const { result, log } = run();
  expect(result.status).toBe(42);
  expect(log).toMatch(
    /bunx vitest run[\s\S]*stop -t 20 openbase[\s\S]*docker ps -aq --filter network=openbase-sessions-conformance-unit --filter label=openbase.managed[\s\S]*docker network rm openbase-sessions-conformance-unit[\s\S]*down -v --remove-orphans/,
  );
});

test("removes the log reader and function volumes on its network", () => {
  const { result, log } = run();
  expect(result.status).toBe(42);
  expect(log).toMatch(
    /docker ps -aq --filter label=openbase.seccomp_log --filter label=openbase.network=openbase-sessions-conformance-unit[\s\S]*docker rm -fv reader-1[\s\S]*docker volume ls -q --filter label=openbase.network=openbase-sessions-conformance-unit[\s\S]*docker volume rm fn-volume-1[\s\S]*docker network rm openbase-sessions-conformance-unit/,
  );
});

test("fails and tears down when a session reaches another", () => {
  const { result, log } = run({ env: { HOSTILE_EXIT: "1" } });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain("TestHostileNeighbourStack");
  expect(log).not.toContain("bunx vitest");
  expect(log).toMatch(/go test[\s\S]*down -v --remove-orphans/);
});

test("never removes a session network it was given", () => {
  const { result, log } = run({
    env: { OPENBASE_SESSION_NETWORK: "obs-x" },
  });
  expect(result.status).toBe(42);
  expect(log).not.toContain("network rm");
  expect(log).not.toContain("network=obs-x --filter label");
});

test("refuses a session network that already exists", () => {
  const { result, log } = run({ networkExists: true });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain(
    "session network already exists: openbase-sessions-conformance-unit",
  );
  expect(log).not.toContain("make image");
});

test("--cleanup removes a run's leftovers by its tag and builds nothing", () => {
  const { result, log } = run({ networkExists: true, args: ["--cleanup"] });
  expect(result.status).toBe(0);
  expect(log).toMatch(
    /-p openbase-conformance-conformance-unit -f \S+docker-compose\.yml down -v --remove-orphans/,
  );
  for (const kind of ["container ls -q -a", "network ls -q", "volume ls -q"])
    expect(log).toContain(
      `docker ${kind} --filter label=com.docker.compose.project=openbase-conformance-conformance-unit`,
    );
  expect(log).toContain("docker network rm openbase-sessions-conformance-unit");
  for (const image of ["openbase", "functions", "browser"])
    expect(log).toContain(`docker image rm openbase/${image}:conformance-unit`);
  expect(log).not.toMatch(/make image|bunx vitest| up /);
});

test("--cleanup needs the run's tag", () => {
  const { result, log } = run({
    env: { OPENBASE_CI_TAG: "" },
    args: ["--cleanup"],
  });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain("--cleanup needs OPENBASE_CI_TAG");
  expect(log).not.toContain(" rm ");
});

test("tears down a partially started stack and never starts the suite", () => {
  const { result, log } = run({ failUp: true });
  expect(result.status).toBe(17);
  expect(log).toMatch(/up -d --build --wait[\s\S]*down -v --remove-orphans/);
  expect(log).not.toContain("bunx vitest");
});

test("runs the suite with a bounded worker pool in its own process group", () => {
  const { result, log } = run();
  expect(result.status).toBe(42);
  expect(log).toMatch(
    /bunx vitest run --pool=forks --maxWorkers=2 --minWorkers=1 url=http:\/\/127\.0\.0\.1:8080 network=openbase-sessions-conformance-unit/,
  );
  const custom = run({ env: { OPENBASE_CONFORMANCE_WORKERS: "1" } });
  expect(custom.log).toContain("--maxWorkers=1");
});

test("uses OPENBASE_PORT for the API and a given session network", () => {
  const { result, log } = run({
    env: { OPENBASE_PORT: "18290", OPENBASE_SESSION_NETWORK: "obs-x" },
  });
  expect(result.status).toBe(42);
  expect(log).toContain("url=http://127.0.0.1:18290 network=obs-x");
});

test.each([
  ["OPENBASE_PORT", "0"],
  ["OPENBASE_PORT", "65536"],
  ["OPENBASE_PORT", "80a"],
  ["OPENBASE_SMTP_PORT", "-1"],
  ["OPENBASE_CONFORMANCE_TIMEOUT", "soon"],
  ["OPENBASE_CONFORMANCE_WORKERS", "0"],
])("rejects %s=%s before building or starting anything", (name, value) => {
  const { result, log } = run({ env: { [name]: value } });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain(name);
  expect(log).toBe("docker compose version\ndocker info\n");
});

test("refuses a compose file that publishes the internal listener", () => {
  const { result, log } = run({ publishInternal: true });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain("never the internal port 8081");
  expect(log).not.toContain("make image");
});

test("stops the whole suite process group at the overall timeout", async () => {
  const { result, log, childPid } = run({
    suite: hangingSuite,
    env: { OPENBASE_CONFORMANCE_TIMEOUT: "3" },
  });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain("overall timeout of 3s");
  expect(log).toMatch(/bunx vitest run[\s\S]*down -v --remove-orphans/);
  expect(childPid).toBeGreaterThan(0);
  expect(await gone(childPid as number)).toBe(true);
}, 30_000);

test("an interrupt kills the suite process group and tears down", async () => {
  const { script, spawnEnv, readLog, cleanup, dir } = setup({
    suite: hangingSuite,
  });
  try {
    const child = spawn("/bin/bash", [script], { env: spawnEnv });
    let stderr = "";
    child.stderr.on("data", (chunk) => {
      stderr += chunk;
    });
    const exited = new Promise<number | null>((resolve) =>
      child.on("exit", (code) => resolve(code)),
    );
    const marker = join(dir, "suite-child");
    for (let i = 0; i < 200 && !existsSync(marker); i++)
      await new Promise((resolve) => setTimeout(resolve, 50));
    expect(existsSync(marker)).toBe(true);
    await new Promise((resolve) => setTimeout(resolve, 100));
    const suitePid = Number(readFileSync(marker, "utf8"));
    child.kill("SIGINT");
    expect(await exited).toBe(130);
    expect(stderr).not.toMatch(/second-test-credential|ob_ci_/);
    expect(readLog()).toMatch(/bunx vitest run[\s\S]*down -v --remove-orphans/);
    expect(await gone(suitePid)).toBe(true);
  } finally {
    cleanup();
  }
}, 30_000);
