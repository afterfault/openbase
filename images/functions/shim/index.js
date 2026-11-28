// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// OpenBase stand-in for @browserbasehq/sdk-functions (MIT).
// defineFn records each function so the OpenBase runner can describe it at
// build time and call it at invocation time.
const registry = (globalThis.__openbaseFunctions ??= new Map());

export function defineFn(name, handler, config = {}) {
  if (typeof name !== "string" || name.length === 0) throw new TypeError("defineFn needs a function name");
  if (typeof handler !== "function") throw new TypeError("defineFn needs a handler function");
  registry.set(name, { name, handler, config: config ?? {} });
}

export default { defineFn };
