import { spawnSync } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, test } from "vitest";

const localScript = new URL(
  "../../scripts/conformance-local.sh",
  import.meta.url,
);

function run({
  compose = true,
  omit,
  failUp = false,
}: {
  compose?: boolean;
  omit?: string;
  failUp?: boolean;
} = {}) {
  const dir = mkdtempSync(join(tmpdir(), "openbase-conformance-"));
  const bin = join(dir, "bin");
  const commands = join(dir, "commands");
  const script = join(dir, "scripts", "conformance-local.sh");
  try {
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
    for (const tool of ["dirname", "mktemp", "rm"])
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
        '  *" config "*) echo \'{"services":{"openbase":{"ports":[{"host_ip":"127.0.0.1","published":"8080","target":8080}]}}}\' ;;',
        '  *" up "*) [[ "$FAIL_UP" == 0 ]] || exit 17 ;;',
        '  *" projects create "*) echo second-project ;;',
        '  *" keys create "*) echo second-test-credential ;;',
        "esac",
      ].join("\n"),
    );
    fake("make", 'echo "make $*" >> "$COMMAND_LOG"');
    fake("bun", 'echo "bun $*" >> "$COMMAND_LOG"');
    fake(
      "bunx",
      [
        'echo "bunx $*" >> "$COMMAND_LOG"',
        '[[ "$CONFORMANCE_API_KEY" == ob_ci_* && "$CONFORMANCE_API_KEY_B" == second-test-credential ]] || exit 99',
        "exit 42",
      ].join("\n"),
    );
    const result = spawnSync("/bin/bash", [script], {
      encoding: "utf8",
      timeout: 10_000,
      env: {
        PATH: bin,
        TMPDIR: dir,
        COMMAND_LOG: commands,
        OPENBASE_CI_TAG: "conformance-unit",
        FAIL_UP: failUp ? "1" : "0",
      },
    });
    const log = readFileSync(commands, "utf8").replaceAll(dir, "<temp>");
    return { result, log };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test.each([
  "docker",
  "bun",
  "node",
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
    /--wait[\s\S]*projects create[\s\S]*keys create[\s\S]*bunx vitest run[\s\S]*down -v --remove-orphans/,
  );
  expect(log).toContain("docker image rm openbase/openbase:conformance-unit");
  expect(log).toContain("docker image rm openbase/browser:conformance-unit");
  expect(result.stdout + result.stderr + log).not.toMatch(
    /second-test-credential|ob_ci_/,
  );
});

test("tears down a partially started stack and never starts the suite", () => {
  const { result, log } = run({ failUp: true });
  expect(result.status).toBe(17);
  expect(log).toMatch(/up -d --build --wait[\s\S]*down -v --remove-orphans/);
  expect(log).not.toContain("bunx vitest");
});
