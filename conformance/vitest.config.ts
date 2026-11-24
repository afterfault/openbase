import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    reporters: ["default", "./src/reporter.ts"],
    projects: [
      { test: { name: "unit", include: ["unit/**/*.test.ts"] } },
      {
        test: {
          name: "live",
          include: ["live/conformance.test.ts"],
          globalSetup: "./src/target-setup.ts",
        },
      },
    ],
  },
});
