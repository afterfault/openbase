// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// The end-to-end test's sites, on port 443: rp.test, a relying party that
// registers and signs in with passkeys (SimpleWebAuthn), and app.test, the
// page that embeds the live view, with the embed's passkey code. rp.test
// lists app.test in /.well-known/webauthn; it accepts credentials made on
// app.test only with RP_RELATED=1.
import { generateAuthenticationOptions, generateRegistrationOptions, verifyAuthenticationResponse, verifyRegistrationResponse } from "@simplewebauthn/server";

const dir = process.env.CERT_DIR ?? ".";
const RP_ID = "rp.test";
const origins = process.env.RP_RELATED === "1" ? ["https://rp.test", "https://app.test"] : ["https://rp.test"];
let challenge = "";
const creds: { id: string; publicKey: Uint8Array; counter: number }[] = [];

const rpPage = `<!doctype html><meta charset=utf-8><title>Test RP</title><h1>Test RP</h1><script>
async function api(p, b) { const r = await fetch(p, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(b || {}) }); return r.json(); }
const fail = (e) => ({ pageError: e.name + ": " + e.message });
window.register = async (user) => { const o = await api("/reg/options", { user }); try { const c = await navigator.credentials.create({ publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(o) }); return await api("/reg/verify", c.toJSON()); } catch (e) { return fail(e); } };
window.login = async () => { const o = await api("/auth/options"); try { const c = await navigator.credentials.get({ publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(o) }); return await api("/auth/verify", c.toJSON()); } catch (e) { return fail(e); } };
</script>`;
const appPage = `<!doctype html><meta charset=utf-8><title>Embed</title><h1>Embed</h1><script src="/embed.js"></script>`;

const json = (v: unknown, status = 200) => Response.json(v, { status });
const clientOrigin = (body: { response: { clientDataJSON: string } }) => JSON.parse(Buffer.from(body.response.clientDataJSON, "base64url").toString()).origin;

Bun.serve({
  port: 443,
  tls: { cert: Bun.file(dir + "/cert.pem"), key: Bun.file(dir + "/key.pem") },
  async fetch(req) {
    const u = new URL(req.url);
    const host = (req.headers.get("host") ?? "").split(":")[0];
    if (host === "app.test") {
      if (u.pathname === "/embed.js") return new Response(Bun.file(dir + "/embed.js"), { headers: { "content-type": "text/javascript" } });
      return new Response(appPage, { headers: { "content-type": "text/html" } });
    }
    if (u.pathname === "/") return new Response(rpPage, { headers: { "content-type": "text/html" } });
    if (u.pathname === "/.well-known/webauthn") return json({ origins: ["https://app.test"] });
    const body = await req.json().catch(() => ({}));
    try {
      switch (u.pathname) {
        case "/reg/options": {
          const o = await generateRegistrationOptions({ rpName: "Test RP", rpID: RP_ID, userName: body.user || "alice", authenticatorSelection: { residentKey: "required", userVerification: "preferred" } });
          challenge = o.challenge;
          return json(o);
        }
        case "/reg/verify": {
          const v = await verifyRegistrationResponse({ response: body, expectedChallenge: challenge, expectedOrigin: origins, expectedRPID: RP_ID, requireUserVerification: false });
          if (v.verified && v.registrationInfo) creds.push({ ...v.registrationInfo.credential });
          return json({ verified: v.verified, clientOrigin: clientOrigin(body) });
        }
        case "/auth/options": {
          const o = await generateAuthenticationOptions({ rpID: RP_ID, userVerification: "preferred" });
          challenge = o.challenge;
          return json(o);
        }
        case "/auth/verify": {
          const c = creds.find((x) => x.id === body.id);
          if (!c) return json({ verified: false, error: "unknown credential" }, 400);
          const v = await verifyAuthenticationResponse({ response: body, expectedChallenge: challenge, expectedOrigin: origins, expectedRPID: RP_ID, credential: c, requireUserVerification: false });
          if (v.verified) c.counter = v.authenticationInfo.newCounter;
          return json({ verified: v.verified, clientOrigin: clientOrigin(body) });
        }
      }
    } catch (e) {
      return json({ verified: false, error: String((e as Error).message) }, 400);
    }
    return new Response("not found", { status: 404 });
  },
});
console.log("rp.test and app.test on :443");
