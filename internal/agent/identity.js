// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// The identity script of a stealth session (docs/stealth.md, "What the
// browser reports"). The agent runs it before any page or worker script, in
// every frame and worker, with the same settings everywhere, so a worker or
// an iframe answers as its page does. It changes only what Chromium on a
// Linux server reports differently from Chrome on a Windows desktop:
//
//   - WebGL: the GPU (an ANGLE Direct3D 11 string) and the limits,
//     precisions and extensions that GPU reports, in place of SwiftShader's;
//   - speech voices: the voices Chrome on Windows lists, when Chromium has
//     none;
//   - navigator.platform in workers (pages get it from the browser), and
//     navigator.hardwareConcurrency, at most the threads of a laptop CPU
//     that pairs with that GPU;
//   - console: an Error passed to a console method is logged as its name
//     and message, so logging it runs no page code while a DevTools client
//     listens (Runtime.enable reads the error's name and stack). An error
//     inside a logged object or array is still previewed.
//
// Every replaced function is a Proxy of the native one: it keeps the
// native's name, length, prototype and property layout, Function.prototype
// .toString shows its native source, and errors it throws carry no frame of
// this script.
function (cfg) {
  "use strict";
  const G = globalThis;
  const R = Reflect;
  const apply = R.apply;
  const getDesc = Object.getOwnPropertyDescriptor;
  const define = Object.defineProperty;
  const getProto = Object.getPrototypeOf;
  const nativeToString = Function.prototype.toString;
  const sources = new WeakMap();
  const split = String.prototype.split;
  const includes = String.prototype.includes;
  const filter = Array.prototype.filter;
  const join = Array.prototype.join;
  const slice = Array.prototype.slice;
  const isArray = Array.isArray;
  const create = Object.create;
  const reflectGetProto = R.getPrototypeOf;
  const reflectSetProto = R.setPrototypeOf;
  const P = Proxy;
  const TypeError_ = TypeError;
  const I32 = Int32Array;
  const F32 = Float32Array;
  const wmHas = WeakMap.prototype.has;
  const wmGet = WeakMap.prototype.get;
  const wmSet = WeakMap.prototype.set;
  const wmDelete = WeakMap.prototype.delete;
  const mapGet = Map.prototype.get;
  const setHas = Set.prototype.has;
  // A page can replace built-in methods; this script calls only the ones
  // it held before any page script ran.
  const has = (m, k) => apply(wmHas, m, [k]);
  const get = (m, k) => apply(wmGet, m, [k]);
  const put = (m, k, v) => apply(wmSet, m, [k, v]);
  const drop = (m, k) => apply(wmDelete, m, [k]);

  const ErrorC = Error;
  const mark = Symbol.for(cfg.tag);
  // Run once per realm: a second copy (a frame or worker the agent reaches
  // twice) finds the first by the session's own tag.
  try {
    if (apply(Function.prototype.toString, mark, []) === cfg.tag) return;
  } catch {}

  // ours reports whether a call site is a frame of this script.
  function ours(site) {
    try {
      return site.getScriptNameOrSourceURL() === cfg.tag;
    } catch {
      return false;
    }
  }

  // clean removes this script's frames from an error's stack. Chromium
  // keeps the stack in an own accessor: it is read and written through it,
  // so its shape stays native. A page that formats stacks itself
  // (Error.prepareStackTrace) is handed the call sites without this
  // script's.
  function clean(e) {
    try {
      if (e === null || typeof e !== "object") return e;
      const d = getDesc(e, "stack");
      if (!d) return e;
      const hook = getDesc(ErrorC, "prepareStackTrace");
      if (typeof d.get === "function" && hook && typeof hook.value === "function" && hook.configurable) {
        const pageHook = hook.value;
        define(ErrorC, "prepareStackTrace", {
          value: (err, sites) => apply(pageHook, ErrorC, [err, apply(filter, sites, [(s) => !ours(s)])]),
          writable: true,
          configurable: true,
          enumerable: hook.enumerable,
        });
        try {
          apply(d.get, e, []);
        } finally {
          define(ErrorC, "prepareStackTrace", hook);
        }
        return e;
      }
      const s = typeof d.get === "function" ? apply(d.get, e, []) : d.value;
      if (typeof s === "string" && apply(includes, s, [cfg.tag])) {
        const lines = apply(filter, apply(split, s, ["\n"]), [(l) => !apply(includes, l, [cfg.tag])]);
        const out = apply(join, lines, ["\n"]);
        if (typeof d.set === "function") apply(d.set, e, [out]);
        else if (d.writable || d.configurable) define(e, "stack", { value: out, writable: d.writable, configurable: d.configurable, enumerable: d.enumerable });
      }
    } catch {}
    return e;
  }

  // ourFrames is how many frames this script adds below a native it calls
  // (the Proxy trap and the replacement); the stack trace limit is raised
  // by as many while it runs, so a page sees as many of its own frames.
  const ourFrames = 2;

  // disguise wraps a native function: run(native, this, args) answers calls.
  function disguise(native, run) {
    let self;
    const handler = {
      apply(target, that, args) {
        const limit = getDesc(ErrorC, "stackTraceLimit");
        const raise = limit && limit.writable && typeof limit.value === "number";
        if (raise) ErrorC.stackTraceLimit = limit.value + ourFrames;
        try {
          return run(target, that, args);
        } catch (e) {
          throw clean(e);
        } finally {
          if (raise) ErrorC.stackTraceLimit = limit.value;
        }
      },
      // A native refuses a prototype chain through itself; a Proxy cannot
      // see the cycle, so it is checked here.
      setPrototypeOf(target, proto) {
        for (let o = proto, n = 0; o !== null && n < 10000; o = reflectGetProto(o), n++) {
          if (o === self) throw clean(new TypeError_("Cyclic __proto__ value"));
        }
        return reflectSetProto(target, proto);
      },
    };
    self = new P(native, handler);
    put(sources, self, apply(nativeToString, native, []));
    return self;
  }

  function method(obj, key, run) {
    const d = obj && getDesc(obj, key);
    if (!d || typeof d.value !== "function") return;
    d.value = disguise(d.value, run);
    define(obj, key, d);
  }

  function accessor(obj, key, get, set) {
    const d = obj && getDesc(obj, key);
    if (!d || typeof d.get !== "function") return;
    d.get = disguise(d.get, get);
    if (set && typeof d.set === "function") d.set = disguise(d.set, set);
    define(obj, key, d);
  }

  method(Function.prototype, "toString", (native, that, args) =>
    that === mark ? cfg.tag : has(sources, that) ? get(sources, that) : apply(native, that, args),
  );

  // WebGL.
  const gpu = cfg.gpu;
  if (gpu) {
    const hidden = new Set(gpu.hideExtensions || []);
    const hide = (n) => typeof n === "string" && apply(setHas, hidden, [n]);
    const limits = (o) => new Map(o ? Object.entries(o).map(([k, v]) => [Number(k), v]) : []);
    const I32P = I32.prototype;
    const F32P = F32.prototype;
    const HIGH_FLOAT = 0x8df2;
    const HIGH_INT = 0x8df5;
    const LOW_FLOAT = 0x8df0;
    const MEDIUM_INT = 0x8df4;
    for (const [ctor, params] of [
      [G.WebGLRenderingContext, limits(gpu.webgl)],
      [G.WebGL2RenderingContext, limits(gpu.webgl2)],
    ]) {
      if (!ctor) continue;
      const proto = ctor.prototype;
      method(proto, "getParameter", (native, that, args) => {
        const v = apply(native, that, args);
        const p = args[0];
        if (typeof v === "string") {
          if (p === 0x9245) return gpu.vendor; // UNMASKED_VENDOR_WEBGL
          if (p === 0x9246) return gpu.renderer; // UNMASKED_RENDERER_WEBGL
          return v;
        }
        const want = typeof p === "number" ? apply(mapGet, params, [p]) : undefined;
        if (want === undefined || v === null) return v;
        if (typeof want === "number") return typeof v === "number" ? want : v;
        if (typeof v === "object" && getProto(v) === I32P) return new I32(want);
        if (typeof v === "object" && getProto(v) === F32P) return new F32(want);
        return v;
      });
      method(proto, "getSupportedExtensions", (native, that, args) => {
        const v = apply(native, that, args);
        return isArray(v) ? apply(filter, v, [(n) => !hide(n)]) : v;
      });
      method(proto, "getExtension", (native, that, args) => {
        const v = apply(native, that, args);
        return hide(args[0]) ? null : v;
      });
      // Direct3D reports full float and int precision at every level.
      method(proto, "getShaderPrecisionFormat", (native, that, args) => {
        const t = args[1];
        if (typeof t === "number" && t >= LOW_FLOAT && t <= MEDIUM_INT && t !== HIGH_FLOAT) {
          return apply(native, that, [args[0], t < HIGH_FLOAT ? HIGH_FLOAT : HIGH_INT]);
        }
        return apply(native, that, args);
      });
    }
  }

  // Speech voices, when the browser has none.
  if (cfg.voices && cfg.voices.length && G.SpeechSynthesis && G.SpeechSynthesisVoice) {
    const VP = G.SpeechSynthesisVoice.prototype;
    const data = new WeakMap();
    const voices = cfg.voices.map((v) => {
      const o = create(VP);
      put(data, o, v);
      return o;
    });
    method(G.SpeechSynthesis.prototype, "getVoices", (native, that, args) => {
      const v = apply(native, that, args);
      return v.length ? v : apply(slice, voices, []);
    });
    for (const key of ["voiceURI", "name", "lang", "localService", "default"]) {
      accessor(VP, key, (native, that, args) => (has(data, that) ? get(data, that)[key] : apply(native, that, args)));
    }
    // An utterance keeps a listed voice; it speaks with the default one.
    const chosen = new WeakMap();
    if (G.SpeechSynthesisUtterance) {
      accessor(
        G.SpeechSynthesisUtterance.prototype,
        "voice",
        (native, that, args) => {
          const v = apply(native, that, args);
          return v === null && has(chosen, that) ? get(chosen, that) : v;
        },
        (native, that, args) => {
          if (has(data, args[0])) {
            apply(native, that, [null]);
            put(chosen, that, args[0]);
            return undefined;
          }
          drop(chosen, that);
          return apply(native, that, args);
        },
      );
    }
  }

  // navigator.platform in pages and workers. Workers have no user agent
  // override of it, and a page's can be lost on a cross-process navigation.
  if (cfg.platform) {
    for (const C of [G.Navigator, G.WorkerNavigator]) {
      if (!C) continue;
      accessor(C.prototype, "platform", (native, that, args) => {
        apply(native, that, args);
        return cfg.platform;
      });
    }
  }
  if (cfg.maxCores > 0) {
    for (const C of [G.Navigator, G.WorkerNavigator]) {
      if (!C) continue;
      accessor(C.prototype, "hardwareConcurrency", (native, that, args) => {
        const n = apply(native, that, args);
        return n > cfg.maxCores ? cfg.maxCores : n;
      });
    }
  }

  // Console: an Error is logged as its name and message.
  const isError = typeof Error.isError === "function" ? Error.isError : (v) => v instanceof Error;
  const errorNames = new Map();
  for (const C of [Error, TypeError, RangeError, SyntaxError, ReferenceError, EvalError, URIError, G.AggregateError]) {
    if (C) errorNames.set(C.prototype, C.name);
  }
  const domName = G.DOMException && getDesc(G.DOMException.prototype, "name");
  const domMessage = G.DOMException && getDesc(G.DOMException.prototype, "message");
  function describe(e) {
    const proto = getProto(e);
    if (domName && proto === G.DOMException.prototype) {
      return apply(domName.get, e, []) + ": " + apply(domMessage.get, e, []);
    }
    const name = apply(mapGet, errorNames, [proto]) || "Error";
    const m = getDesc(e, "message");
    return m && typeof m.value === "string" && m.value !== "" ? name + ": " + m.value : name;
  }
  const console = G.console;
  if (console) {
    for (const key of ["assert", "debug", "dir", "dirxml", "error", "info", "log", "table", "trace", "warn", "group", "groupCollapsed"]) {
      method(console, key, (native, that, args) => {
        const safe = [];
        for (let i = 0; i < args.length; i++) {
          const a = args[i];
          safe[i] = a !== null && typeof a === "object" && isError(a) ? describe(a) : a;
        }
        return apply(native, that, safe);
      });
    }
  }
}
