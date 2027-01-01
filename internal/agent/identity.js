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
//   - console: logging an error, alone or inside another object, runs the
//     same page code whether or not a DevTools client listens.
//
// Every replaced function is a Proxy of the native one: it keeps the
// native's name, length, prototype and property layout, and
// Function.prototype.toString shows its native source, also when called
// from another same-origin frame. Errors it throws carry no frame of this
// script. A page function the native calls back while converting an
// argument (valueOf, toString, a getter) runs with this script's two frames
// below it: a script cannot remove frames from a stack it is in.
function (cfg) {
  "use strict";
  const G = globalThis;
  const R = Reflect;
  const apply = R.apply;
  const getDesc = Object.getOwnPropertyDescriptor;
  const define = Object.defineProperty;
  const getProto = Object.getPrototypeOf;
  const nativeToString = Function.prototype.toString;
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
  const capture = Error.captureStackTrace;
  const reflectDelete = R.deleteProperty;
  const mark = Symbol.for(cfg.tag);
  // Run once per realm: a second copy (a frame or worker the agent reaches
  // twice) finds the first by the session's own tag.
  try {
    if (apply(Function.prototype.toString, mark, []) === cfg.tag) return;
  } catch {}

  // sources holds the native source of every function this script
  // replaced. Same-origin frames share one map: a frame takes its parent's
  // (its parent ran first), so any frame's Function.prototype.toString
  // knows the replacements of all of them. The parent's map is asked for
  // only when the parent is same-origin (frameElement is null otherwise,
  // and touching a cross-origin window would throw) and its toString is a
  // proxy, as this script's is.
  const shareKey = Symbol.for(cfg.tag + "/sources");
  let sources = null;
  try {
    const owner = G.frameElement;
    const up = owner ? G.parent : null;
    const F = up && up !== G ? getDesc(up, "Function") : undefined;
    const proto = F && typeof F.value === "function" ? getDesc(F.value, "prototype") : undefined;
    const ts = proto && proto.value ? getDesc(proto.value, "toString") : undefined;
    if (ts && typeof ts.value === "function" && apply(nativeToString, ts.value, []) === "function () { [native code] }") {
      const m = apply(ts.value, shareKey, []);
      apply(wmHas, m, [G]); // throws unless m is a WeakMap
      sources = m;
    }
  } catch {}
  if (sources === null) sources = new WeakMap();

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

  // calledFrom reports whether the nearest frame not of this script is the
  // built-in type.name (Reflect.setPrototypeOf). It reads the call sites
  // through a prepareStackTrace of its own, set only while no page code
  // runs; it answers false when it cannot tell.
  function calledFrom(type, name) {
    const hook = getDesc(ErrorC, "prepareStackTrace");
    const limit = getDesc(ErrorC, "stackTraceLimit");
    if ((hook && !hook.configurable) || !limit || !limit.writable || typeof capture !== "function") return false;
    let sites = null;
    try {
      define(ErrorC, "prepareStackTrace", { value: (e, s) => s, writable: true, configurable: true });
      ErrorC.stackTraceLimit = 16;
      const holder = create(null);
      apply(capture, ErrorC, [holder]);
      sites = holder.stack;
    } catch {
      sites = null;
    } finally {
      if (hook) define(ErrorC, "prepareStackTrace", hook);
      else reflectDelete(ErrorC, "prepareStackTrace");
      ErrorC.stackTraceLimit = limit.value;
    }
    if (!isArray(sites)) return false;
    for (let i = 0; i < sites.length; i++) {
      const s = sites[i];
      if (ours(s)) continue;
      try {
        return s.getTypeName() === type && s.getFunctionName() === name;
      } catch {
        return false;
      }
    }
    return false;
  }

  // ourFrames is how many frames this script adds below a native it calls
  // (the Proxy trap and the replacement); the stack trace limit is raised
  // by as many while it runs, so a page sees as many of its own frames.
  const ourFrames = 2;

  // calledBack reports whether converting args can run page code: an
  // object or function argument has its valueOf, toString or getters read.
  // The stack trace limit is left alone then, since the page would see it.
  function calledBack(args) {
    for (let i = 0; i < args.length; i++) {
      const a = args[i];
      if ((typeof a === "object" && a !== null) || typeof a === "function") return true;
    }
    return false;
  }

  // disguise wraps a native function: run(native, this, args) answers calls.
  function disguise(native, run) {
    let self;
    const handler = {
      apply(target, that, args) {
        const limit = getDesc(ErrorC, "stackTraceLimit");
        const raise = limit && limit.writable && typeof limit.value === "number" && !calledBack(args);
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
      // see the cycle, so it is checked here. Reflect.setPrototypeOf then
      // returns false, Object.setPrototypeOf and __proto__ throw.
      setPrototypeOf(target, proto) {
        for (let o = proto, n = 0; o !== null && n < 10000; o = reflectGetProto(o), n++) {
          if (o === self) {
            if (calledFrom("Reflect", "setPrototypeOf")) return false;
            throw clean(new TypeError_("Cyclic __proto__ value"));
          }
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
    that === mark ? cfg.tag : that === shareKey ? sources : has(sources, that) ? get(sources, that) : apply(native, that, args),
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
    // A profile limit is a capacity: a page that allocates up to it must
    // succeed, so the renderer's own value wins when it is lower. Ranges
    // (ALIASED_POINT_SIZE_RANGE, ALIASED_LINE_WIDTH_RANGE) narrow to both.
    const RANGES = new Set([0x846d, 0x846e]);
    const taLength = getDesc(getProto(I32.prototype), "length").get;
    const lower = (a, b) => (a < b ? a : b);
    const higher = (a, b) => (a > b ? a : b);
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
        if (typeof want === "number") return typeof v === "number" ? lower(v, want) : v;
        const C = typeof v === "object" ? (getProto(v) === I32P ? I32 : getProto(v) === F32P ? F32 : null) : null;
        if (C === null) return v;
        const out = new C(want);
        const n = apply(taLength, v, []);
        if (n !== apply(taLength, out, [])) return v;
        const range = apply(setHas, RANGES, [p]);
        for (let i = 0; i < n; i++) out[i] = range && i === 0 ? higher(v[i], out[i]) : lower(v[i], out[i]);
        return out;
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

  // Console. While a DevTools client listens, V8 builds a preview of each
  // logged object, and the preview of an error formats its stack, which runs
  // the page's Error.prepareStackTrace. Without a client nothing does, but
  // V8 still converts an error to a string (its toString, name and message
  // run once). So an error passed to a console method is converted here the
  // same way and logged as that string, and the page's prepareStackTrace is
  // set aside while V8 previews an error inside another object.
  const isError = typeof Error.isError === "function" ? Error.isError : (v) => v instanceof Error;
  const toStr = String;
  const exec = RegExp.prototype.exec;
  function asLogged(e) {
    try {
      return toStr(e);
    } catch {
      return "Error";
    }
  }
  // Arguments a format string converts with %s, %d, %i or %f are converted,
  // not previewed: they stay as they are.
  function converted(args, from) {
    const out = create(null);
    if (typeof args[from] !== "string") return out;
    const spec = /%([sdifoOc%])/g;
    let at = from + 1;
    for (let m = apply(exec, spec, [args[from]]); m !== null && at < args.length; m = apply(exec, spec, [args[from]])) {
      if (m[1] === "%") continue;
      if (m[1] !== "o" && m[1] !== "O" && m[1] !== "c") out[at] = true;
      at++;
    }
    return out;
  }
  function unhooked(run) {
    const hook = getDesc(ErrorC, "prepareStackTrace");
    if (!hook || !hook.configurable) return run();
    reflectDelete(ErrorC, "prepareStackTrace");
    try {
      return run();
    } finally {
      // Page code a conversion ran may have set its own.
      if (!getDesc(ErrorC, "prepareStackTrace")) define(ErrorC, "prepareStackTrace", hook);
    }
  }
  // Every console method that logs its arguments (the Console standard's
  // logging, grouping and timing methods), on the console and on each one
  // console.context() returns. timeLog's first argument is its label, and
  // assert's its condition; dir, dirxml and table take no format string.
  const logging = ["assert", "debug", "dir", "dirxml", "error", "info", "log", "table", "trace", "warn", "group", "groupCollapsed", "timeLog"];
  const first = { assert: 1, timeLog: 1 };
  const plain = { dir: 1, dirxml: 1, table: 1, timeLog: 1 };
  // For a listening client, console.table previews every cell, a hundred
  // times slower than without one, and pages time it. A table is logged as
  // console.log logs the same value.
  function patchConsole(c) {
    const log = c.log;
    for (const key of logging) {
      const from = first[key] || 0;
      method(c, key, (native, that, args) => {
        let objects = false;
        const keep = plain[key] ? create(null) : converted(args, from);
        const safe = [];
        for (let i = 0; i < args.length; i++) {
          let a = args[i];
          if (i >= from && a !== null && typeof a === "object" && !keep[i]) {
            if (isError(a)) a = asLogged(a);
            else objects = true;
          }
          define(safe, i, { value: a, writable: true, enumerable: true, configurable: true });
        }
        const run = key === "table" && typeof safe[0] !== "string" ? log : native;
        return objects ? unhooked(() => apply(run, that, safe)) : apply(run, that, safe);
      });
    }
  }
  const console = G.console;
  if (console) {
    patchConsole(console);
    method(console, "context", (native, that, args) => {
      const c = apply(native, that, args);
      if (c !== null && typeof c === "object") patchConsole(c);
      return c;
    });
  }
}
