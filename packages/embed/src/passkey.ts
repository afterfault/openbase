// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// The person's side of the passkey relay (docs/passkeys.md): a page in the
// session's browser asks for a passkey, and the person answers it here with
// their own authenticator through navigator.credentials.

/** A passkey request waiting for the person, as GET /live/{id}/passkeys/{req} returns it. */
export interface PasskeyRequest {
  requestId: string;
  kind: "create" | "get";
  rpId: string;
  origin: string;
  crossOrigin: boolean;
  pageId?: string;
  tab?: string;
  userName?: string;
  expiresAt: string;
  /** The page's options, as PublicKeyCredential*OptionsJSON. */
  options?: Record<string, unknown>;
}

/** How the person's browser answered: as the session's page (override) or as this page, for a site that lists it (related origins). */
export type PasskeyRoute = "override" | "related-origins";

/** How answerPasskey may answer. */
export interface AnswerOptions {
  /**
   * When the person's browser refuses the override, answer as this page
   * instead (related origins). Off by default: the credential then carries
   * this page's origin rather than the session page's, and a site that
   * accepts this page's origin (a parent domain of it, or one listing it in
   * /.well-known/webauthn) accepts it for a challenge the session's page
   * chose. Turn it on only when every site the session visits that can ask
   * for such a passkey is one you trust.
   */
  appOrigin?: boolean;
}

/** A passkey the person's browser would not or could not give; message says why in plain words. */
export class PasskeyError extends Error {
  constructor(
    message: string,
    readonly cause?: unknown,
  ) {
    super(message);
    this.name = "PasskeyError";
  }
}

interface JSONParsers {
  parseCreationOptionsFromJSON(o: unknown): PublicKeyCredentialCreationOptions;
  parseRequestOptionsFromJSON(o: unknown): PublicKeyCredentialRequestOptions;
}

type Override = { origin: string; sameOriginWithAncestors?: boolean };

/** Whether e is a browser refusing the remote-desktop override for this page's origin. */
export function overrideRefused(e: unknown): boolean {
  const err = e as { name?: string; message?: string } | undefined;
  return (err?.name === "NotAllowedError" || err?.name === "SecurityError") && /remoteDesktopClientOverride/.test(err?.message ?? "");
}

/**
 * Asks the person's authenticator to answer request and returns the
 * credential's JSON for POST /live/{id}/passkeys/{req}. It first answers as
 * the session's page (the remoteDesktopClientOverride extension, which the
 * person's browser allows only for origins its administrator lists). Only
 * with opts.appOrigin, when the browser refuses that, it asks again as this
 * page, which works for sites that list this origin in /.well-known/webauthn.
 */
export async function answerPasskey(
  request: PasskeyRequest,
  credentials: CredentialsContainer = navigator.credentials,
  parsers: JSONParsers = globalThis.PublicKeyCredential as unknown as JSONParsers,
  opts: AnswerOptions = {},
): Promise<{ response: unknown; route: PasskeyRoute }> {
  if (!request.options) throw new PasskeyError("The request carries no options.");
  if (!parsers?.parseCreationOptionsFromJSON || !parsers.parseRequestOptionsFromJSON) {
    throw new PasskeyError("This browser cannot answer passkey requests for another page; use a current Chrome, Edge, Safari or Firefox.");
  }
  const ext = (request.options.extensions ?? {}) as Record<string, unknown>;
  const override = ext.remoteDesktopClientOverride as Override | undefined;
  const ask = async (withOverride: boolean): Promise<unknown> => {
    const options = request.kind === "create" ? parsers.parseCreationOptionsFromJSON(request.options) : parsers.parseRequestOptionsFromJSON(request.options);
    // The JSON parsers drop extensions they do not know, the override among them.
    const extensions = { ...(options.extensions ?? {}) } as Record<string, unknown>;
    if (withOverride && override) extensions.remoteDesktopClientOverride = override;
    else delete extensions.remoteDesktopClientOverride;
    options.extensions = extensions as AuthenticationExtensionsClientInputs;
    const cred = (request.kind === "create" ? await credentials.create({ publicKey: options as PublicKeyCredentialCreationOptions }) : await credentials.get({ publicKey: options as PublicKeyCredentialRequestOptions })) as
      | (Credential & { toJSON?: () => unknown })
      | null;
    if (!cred || typeof cred.toJSON !== "function") throw new PasskeyError("The browser returned no passkey.");
    return cred.toJSON();
  };
  const policy = "Your browser will not answer for " + request.rpId + " from this page. Your administrator can allow it: the WebAuthenticationRemoteDesktopAllowedOrigins policy, for " + location.origin + ".";
  if (override) {
    try {
      return { response: await ask(true), route: "override" };
    } catch (e) {
      if (!overrideRefused(e)) throw explain(e, request);
      if (!opts.appOrigin) throw new PasskeyError(policy, e);
    }
  } else if (!opts.appOrigin) {
    throw new PasskeyError("The request carries no page origin to answer as.");
  }
  try {
    return { response: await ask(false), route: "related-origins" };
  } catch (e) {
    if (override && (e as Error)?.name === "SecurityError") {
      throw new PasskeyError(
        "Your browser will not answer for " + request.rpId + " from this page. Your administrator can allow it (the WebAuthenticationRemoteDesktopAllowedOrigins policy, for " + location.origin + "), or the site can list this page in its /.well-known/webauthn.",
        e,
      );
    }
    throw explain(e, request);
  }
}

function explain(e: unknown, request: PasskeyRequest): Error {
  const err = e as { name?: string; message?: string };
  if (err?.name === "NotAllowedError") return new PasskeyError("The passkey prompt was closed or timed out.", e);
  if (err?.name === "InvalidStateError" && request.kind === "create") return new PasskeyError("This authenticator already has a passkey for this account.", e);
  if (e instanceof PasskeyError) return e;
  return new PasskeyError((err?.name ? err.name + ": " : "") + (err?.message ?? String(e)), e);
}
