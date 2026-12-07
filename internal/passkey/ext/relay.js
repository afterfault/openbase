// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// The passkey relay (docs/passkeys.md): this extension takes the browser's
// WebAuthn requests through chrome.webAuthenticationProxy and holds them for
// OpenBase, which asks the person in control to answer each one with their
// own authenticator. It never answers a request by itself: one no one claims
// is refused, and so is one that runs out of time.
"use strict";

const api = chrome.webAuthenticationProxy;
// A request no one claims is refused after this long, so a page never
// waits on a relay with no person behind it.
const UNCLAIMED_MS = 4000;
// How long a claimed request may wait for the person, at most and at least.
const MAX_MS = 120000;
const MIN_MS = 15000;

const pending = new Map();

// notify tells OpenBase's connections (a CDP binding) that a request came
// or ended.
function notify(kind, p, outcome) {
  try {
    if (typeof self.__obPasskeyEvent === "function") {
      self.__obPasskeyEvent(JSON.stringify({ kind, requestId: p.requestId, type: p.type, outcome: outcome || "" }));
    }
  } catch {
    // No one is listening: the request is refused when unclaimed.
  }
}

function take(id) {
  const p = pending.get(id);
  if (!p) return undefined;
  clearTimeout(p.timer);
  pending.delete(id);
  return p;
}

async function fail(id, name, message, outcome) {
  const p = take(id);
  if (!p) return false;
  const done = p.type === "create" ? api.completeCreateRequest : api.completeGetRequest;
  try {
    await done({ requestId: p.requestId, error: { name: String(name), message: String(message) } });
  } finally {
    notify("ended", p, outcome || "declined");
  }
  return true;
}

function add(type, requestId, json) {
  const p = { type, requestId, json, claimed: false, meta: null, deadline: 0 };
  p.timer = setTimeout(() => void fail(requestId, "NotAllowedError", "No one approved this passkey request.", "unanswered"), UNCLAIMED_MS);
  pending.set(requestId, p);
  notify("request", p);
}

api.onCreateRequest.addListener((r) => add("create", r.requestId, r.requestDetailsJson));
api.onGetRequest.addListener((r) => add("get", r.requestId, r.requestDetailsJson));
// Sites ask whether a platform authenticator exists before they offer a
// passkey; the person's authenticator answers through the relay.
api.onIsUvpaaRequest.addListener((r) => void api.completeIsUvpaaRequest({ requestId: r.requestId, isUvpaa: true }));
api.onRequestCanceled.addListener((id) => {
  const p = take(id);
  if (p) notify("ended", p, "canceled");
});

const view = (p) => ({ requestId: p.requestId, type: p.type, claimed: p.claimed, options: p.claimed ? p.json : "", meta: p.meta, deadline: p.deadline });

self.__obPasskey = {
  // The requests waiting now; a claimed one carries its options.
  list: () => [...pending.values()].map(view),
  // Claims a request once: it then waits up to ms for the person. meta is
  // what OpenBase records with it (the page it came from). Returns the
  // request, or null when it is gone or claimed already.
  claim(id, ms, meta) {
    const p = pending.get(id);
    if (!p || p.claimed) return null;
    p.claimed = true;
    p.meta = meta || null;
    clearTimeout(p.timer);
    const t = Math.max(MIN_MS, Math.min(MAX_MS, Number(ms) || MAX_MS));
    p.deadline = Date.now() + t;
    p.timer = setTimeout(() => void fail(id, "NotAllowedError", "The passkey request timed out.", "expired"), t);
    return view(p);
  },
  // Records which page a claimed request came from.
  meta(id, meta) {
    const p = pending.get(id);
    if (p && p.claimed) p.meta = meta || null;
    return Boolean(p);
  },
  // Answers a claimed request with the person's credential, the JSON of
  // PublicKeyCredential.toJSON().
  async complete(id, responseJson) {
    const p = pending.get(id);
    if (!p || !p.claimed) return false;
    take(id);
    const done = p.type === "create" ? api.completeCreateRequest : api.completeGetRequest;
    try {
      await done({ requestId: p.requestId, responseJson: String(responseJson) });
    } catch (e) {
      notify("ended", p, "failed");
      throw e;
    }
    notify("ended", p, "completed");
    return true;
  },
  fail,
};

// Only one extension can proxy a browser's requests; the agent loads no
// other extension that asks to.
self.__obPasskeyReady = api.attach().then(
  (err) => (err ? String(err) : "attached"),
  (e) => String(e && e.message ? e.message : e),
);
