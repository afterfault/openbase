// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// A minimal WebMCP polyfill (document.modelContext, W3C Web Machine Learning
// CG draft) for browsers that do not expose the API. OpenBase reads and runs
// the tools a page registers through it with getTools and executeTool. It
// steps aside where the browser has its own.
(() => {
  if ("modelContext" in Document.prototype || "modelContext" in document) return;
  const registry = new Map();
  const handles = new WeakMap();
  const target = new EventTarget();
  const changed = () => queueMicrotask(() => target.dispatchEvent(new Event("toolchange")));
  const fail = (name, message) => Promise.reject(new DOMException(message, name));
  const context = {
    registerTool(tool, options = {}) {
      if (!tool || typeof tool.name !== "string" || tool.name === "") return Promise.reject(new TypeError("tool.name must be a non-empty string"));
      if (typeof tool.description !== "string") return Promise.reject(new TypeError("tool.description must be a string"));
      if (typeof tool.execute !== "function") return Promise.reject(new TypeError("tool.execute must be a function"));
      let schema;
      try {
        schema = tool.inputSchema === undefined ? undefined : JSON.parse(JSON.stringify(tool.inputSchema));
      } catch (e) {
        return Promise.reject(e);
      }
      if (registry.has(tool.name)) return fail("InvalidStateError", "a tool named " + tool.name + " is already registered");
      const signal = options && options.signal;
      if (signal && signal.aborted) return Promise.resolve();
      const entry = {
        name: tool.name,
        title: typeof tool.title === "string" ? tool.title : "",
        description: tool.description,
        inputSchema: schema,
        annotations: Object.assign({}, tool.annotations || {}),
        execute: tool.execute,
      };
      registry.set(tool.name, entry);
      if (signal) {
        signal.addEventListener("abort", () => {
          if (registry.get(entry.name) === entry) {
            registry.delete(entry.name);
            changed();
          }
        }, {once: true});
      }
      changed();
      return Promise.resolve();
    },
    waitForToolsUntil() {},
    getTools() {
      return Promise.resolve(Array.from(registry.values(), (e) => {
        const t = Object.freeze({
          name: e.name, title: e.title, description: e.description,
          inputSchema: e.inputSchema, outputSchema: null,
          annotations: Object.freeze(Object.assign({}, e.annotations)),
          origin: location.origin,
        });
        handles.set(t, e);
        return t;
      }));
    },
    async executeTool(tool, input = {}, options = {}) {
      const e = handles.get(tool);
      if (!e || registry.get(e.name) !== e) throw new DOMException("the tool is no longer registered", "NotFoundError");
      const signal = (options && options.signal) || new AbortController().signal;
      const out = await e.execute(input, {signal});
      return JSON.stringify(out === undefined ? null : out);
    },
    addEventListener: target.addEventListener.bind(target),
    removeEventListener: target.removeEventListener.bind(target),
    dispatchEvent: target.dispatchEvent.bind(target),
  };
  Object.defineProperty(Document.prototype, "modelContext", {configurable: true, enumerable: true, get() { return context; }});
})();
