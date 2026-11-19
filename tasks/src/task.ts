import type { Page } from "playwright";
import type { RunError } from "./failure.js";

export type Requirement = "contexts" | "uploads" | "downloads" | "keepAlive";

export type Evidence = {
  stagePage: Page;
  attachUpload: () => Promise<void>;
};

export type Stage = {
  goal: string;
  startUrl?: string;
  prepare?: (page: Page) => Promise<void>;
  oracle: (evidence: Evidence) => Promise<string | void>;
  checkpoint?: (page: Page) => Promise<boolean>;
  next?: "reconnect" | "restore";
};

export type GradeInput = {
  pages: Page[];
  answer: string;
  download: (name: string) => Promise<Uint8Array | undefined>;
};

export type Task = {
  id: string;
  phase: 0 | 1;
  requires: readonly Requirement[];
  stages: readonly [Stage, ...Stage[]];
  grade: (evidence: GradeInput) => Promise<string | RunError>;
};
