// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { answerPasskey, type OpenBaseBrowser, type PasskeyRequest } from "../src/index";
import { FakeSocket, frame, Server, until } from "./fakes";

const parsers = {
  parseCreationOptionsFromJSON: (o: Record<string, unknown>) => ({ ...o, extensions: { credProps: true } }) as unknown as PublicKeyCredentialCreationOptions,
  parseRequestOptionsFromJSON: (o: Record<string, unknown>) => ({ ...o }) as unknown as PublicKeyCredentialRequestOptions,
};

const override = { origin: "https://rp.test", sameOriginWithAncestors: true };
const request = (kind: "create" | "get" = "get"): PasskeyRequest => ({
  requestId: "-7",
  kind,
  rpId: "rp.test",
  origin: "https://rp.test",
  crossOrigin: false,
  expiresAt: new Date(Date.now() + 60_000).toISOString(),
  options: { challenge: "Y2hhbGxlbmdl", rpId: "rp.test", extensions: { remoteDesktopClientOverride: override } },
});

/** A navigator.credentials that records each call and answers with fn. */
function creds(fn: (publicKey: Record<string, unknown>) => unknown) {
  const calls: Record<string, unknown>[] = [];
  const answer = async (o: { publicKey: Record<string, unknown> }) => {
    calls.push(o.publicKey);
    const r = fn(o.publicKey);
    if (r instanceof Error) throw r;
    return { toJSON: () => r };
  };
  return { calls, c: { create: answer, get: answer } as unknown as CredentialsContainer };
}

const err = (name: string, message: string) => Object.assign(new Error(message), { name });

describe("answerPasskey", () => {
  test("answers as the session's page with the override the request carries", async () => {
    const { calls, c } = creds(() => ({ id: "cred" }));
    const out = await answerPasskey(request("create"), c, parsers);
    expect(out).toEqual({ response: { id: "cred" }, route: "override" });
    expect(calls).toHaveLength(1);
    // The parser drops the override; it is added back, and kept beside the other extensions.
    expect(calls[0]?.extensions).toEqual({ credProps: true, remoteDesktopClientOverride: override });
  });

  test("with appOrigin, falls back to the site's related origins when the browser refuses the override", async () => {
    const { calls, c } = creds((pk) =>
      (pk.extensions as Record<string, unknown>)?.remoteDesktopClientOverride
        ? err("NotAllowedError", "This origin is not permitted to use the 'remoteDesktopClientOverride' extension.")
        : { id: "ror" },
    );
    const out = await answerPasskey(request(), c, parsers, { appOrigin: true });
    expect(out.route).toBe("related-origins");
    expect(calls).toHaveLength(2);
    expect((calls[1]?.extensions as Record<string, unknown> | undefined)?.remoteDesktopClientOverride).toBeUndefined();
  });

  test("without appOrigin, a refused override is not retried as this page", async () => {
    // Answering as this page would give the session's page a credential
    // bearing this page's origin, which a parent-domain site accepts.
    const { calls, c } = creds(() => err("NotAllowedError", "This origin is not permitted to use the 'remoteDesktopClientOverride' extension."));
    await expect(answerPasskey(request(), c, parsers)).rejects.toThrow(/WebAuthenticationRemoteDesktopAllowedOrigins/);
    expect(calls).toHaveLength(1);
    const bare = request();
    bare.options = { challenge: "Y2hhbGxlbmdl", rpId: "rp.test" };
    await expect(answerPasskey(bare, c, parsers)).rejects.toThrow(/no page origin/);
    expect(calls).toHaveLength(1);
  });

  test("says plainly what to change when neither way is allowed", async () => {
    const { c } = creds((pk) =>
      (pk.extensions as Record<string, unknown>)?.remoteDesktopClientOverride
        ? err("NotAllowedError", "This origin is not permitted to use the 'remoteDesktopClientOverride' extension.")
        : err("SecurityError", "The relying party ID is not a registrable domain suffix of the current origin."),
    );
    await expect(answerPasskey(request(), c, parsers, { appOrigin: true })).rejects.toThrow(/WebAuthenticationRemoteDesktopAllowedOrigins.*well-known\/webauthn/);
  });

  test("a closed prompt is not retried another way", async () => {
    const { calls, c } = creds(() => err("NotAllowedError", "The operation either timed out or was not allowed."));
    await expect(answerPasskey(request(), c, parsers)).rejects.toThrow("The passkey prompt was closed or timed out.");
    expect(calls).toHaveLength(1);
  });
});

let server: Server;
const VIEWER = "https://ob.test/live/S1?live=tok";

beforeEach(() => {
  server = new Server();
  FakeSocket.all = [];
  Object.assign(globalThis, { fetch: server.fetch, WebSocket: FakeSocket });
  document.body.replaceChildren();
});
afterEach(() => document.body.replaceChildren());

async function mount(attrs: Record<string, string>): Promise<OpenBaseBrowser> {
  const el = document.createElement("openbase-browser");
  for (const [k, v] of Object.entries({ "viewer-url": VIEWER, ...attrs })) el.setAttribute(k, v);
  document.body.append(el);
  await until(() => FakeSocket.all.length === 1, "the screencast socket");
  return el;
}

const event = (r: PasskeyRequest) => {
  const { options, ...data } = r;
  return data;
};

describe("<openbase-browser> passkey consent", () => {
  test("shows the site and page, then answers with the person's passkey", async () => {
    server.control = { holder: "human", by: "viewer" };
    const el = await mount({ control: "" });
    await until(() => el.holder === "human", "control");
    const r = request();
    server.passkeys.set(r.requestId, r as unknown as Record<string, unknown>);
    const st = await server.stream(1);
    st.write(frame(1, "passkey.requested", event(r)));
    await until(() => el.passkeyRequests.length === 1, "the consent card");
    const card = el.shadowRoot?.querySelector(".passkey") as HTMLElement;
    expect(card.textContent).toContain("Sign in with a passkey?");
    expect(card.textContent).toContain("rp.test");
    expect(card.textContent).toContain("https://rp.test");
    const { calls, c } = creds(() => ({ id: "cred", type: "public-key" }));
    Object.defineProperty(navigator, "credentials", { value: c, configurable: true });
    Object.assign(globalThis, { PublicKeyCredential: parsers });
    (card.querySelector("button.act") as HTMLButtonElement).click();
    await until(() => el.passkeyRequests.length === 0, "the answer");
    expect(calls).toHaveLength(1);
    const post = server.requests.find((q) => q.method === "POST" && q.url.includes("/passkeys/"));
    expect(post?.url).toBe("https://ob.test/live/S1/passkeys/-7");
    expect(JSON.parse(post?.body ?? "{}")).toEqual({ response: { id: "cred", type: "public-key" } });
    expect(post?.token).toBe("renewed");
  });

  test("the card takes no focus, and shows the account name read with the request", async () => {
    server.control = { holder: "human", by: "viewer" };
    const el = await mount({ control: "" });
    await until(() => el.holder === "human", "control");
    const r = { ...request("create"), userName: "alice@example.com" };
    server.passkeys.set(r.requestId, r as unknown as Record<string, unknown>);
    const { userName, ...announced } = event(r);
    expect(userName).toBe("alice@example.com");
    (await server.stream(1)).write(frame(1, "passkey.requested", announced));
    await until(() => el.passkeyRequests.length === 1, "the consent card");
    const card = el.shadowRoot?.querySelector(".passkey") as HTMLElement;
    await until(() => (card.textContent ?? "").includes("alice@example.com"), "the account name");
    expect(el.shadowRoot?.activeElement ?? null).toBeNull();
  });

  test("Deny declines the request", async () => {
    server.control = { holder: "human", by: "viewer" };
    const el = await mount({ control: "" });
    await until(() => el.holder === "human", "control");
    const r = request("create");
    server.passkeys.set(r.requestId, r as unknown as Record<string, unknown>);
    (await server.stream(1)).write(frame(1, "passkey.requested", event(r)));
    await until(() => el.passkeyRequests.length === 1, "the consent card");
    const no = el.shadowRoot?.querySelector(".passkey button.quiet") as HTMLButtonElement;
    expect(no.textContent).toBe("Deny");
    no.click();
    await until(() => el.passkeyRequests.length === 0, "the decline");
    const post = server.requests.find((q) => q.method === "POST" && q.url.includes("/passkeys/"));
    expect(JSON.parse(post?.body ?? "{}")).toEqual({ decline: true });
  });

  test("no card while the agent holds control or the link only watches", async () => {
    const el = await mount({});
    const st = await server.stream(1);
    st.write(frame(1, "passkey.requested", event(request())));
    await until(() => el.connection?.lastSeq === 1, "event 1");
    expect(el.passkeyRequests).toHaveLength(0);
    expect(el.shadowRoot?.querySelector(".passkey")).toBeNull();
  });

  test("taking control shows a request that was already waiting; passkey.ended removes it", async () => {
    const el = await mount({ control: "" });
    const r = request();
    server.passkeys.set(r.requestId, r as unknown as Record<string, unknown>);
    await el.setControl("human");
    await until(() => el.passkeyRequests.length === 1, "the waiting request");
    const st = await server.stream(1);
    st.write(frame(1, "passkey.ended", { requestId: r.requestId, outcome: "canceled" }));
    await until(() => el.passkeyRequests.length === 0, "the card to go");
  });
});
