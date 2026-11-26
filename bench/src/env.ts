// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Facts recorded next to every result: machine, software versions, commit.
import { execFileSync } from "node:child_process";
import { cpus, freemem, release, totalmem } from "node:os";

const run = (cmd: string, args: string[]) => {
  try {
    return execFileSync(cmd, args, {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
      timeout: 10_000,
    }).trim();
  } catch {
    return "";
  }
};

export type MachineSpec = Record<string, string | number>;

export function machineSpec(): MachineSpec {
  const cpu = cpus();
  return {
    // A label, not the real host name, so published results don't name a machine.
    host: (process.env.BENCH_HOST_LABEL || "bench-host").replace(/[^\w.-]/g, "").slice(0, 40),
    os: process.platform + " " + release(),
    cpu: cpu[0]?.model ?? "unknown",
    cores: cpu.length,
    memGiB: Number((totalmem() / 2 ** 30).toFixed(1)),
    freeGiBAtStart: Number((freemem() / 2 ** 30).toFixed(1)),
    node: process.version,
    docker: run("docker", ["version", "--format", "{{.Server.Version}}"]),
  };
}

export function gitCommit(): string {
  return process.env.BENCH_COMMIT ?? (run("git", ["rev-parse", "--short=12", "HEAD"]) || "unknown");
}

export function gitDirty(): boolean {
  return run("git", ["status", "--porcelain", "--untracked-files=no"]).length > 0;
}
