// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { type FormEvent, useEffect, useState } from "react";
import { api, auth } from "./api";
import { ProjectView } from "./project";
import { Projects } from "./projects";
import { SessionView } from "./session";

// Routes live in the hash: #/, #/p/<project>/<tab>, #/p/<project>/s/<session>.
function useRoute() {
  const [hash, setHash] = useState(location.hash);
  useEffect(() => {
    const on = () => setHash(location.hash);
    addEventListener("hashchange", on);
    return () => removeEventListener("hashchange", on);
  }, []);
  return hash.replace(/^#\/?/, "").split("/").filter(Boolean);
}

export function App() {
  const [signedIn, setSignedIn] = useState(!!auth.get());
  useEffect(() => {
    const out = () => {
      auth.clear();
      setSignedIn(false);
    };
    addEventListener("openbase:unauthorized", out);
    return () => removeEventListener("openbase:unauthorized", out);
  }, []);
  const route = useRoute();
  if (!signedIn) return <SignIn onDone={() => setSignedIn(true)} />;
  let page = <Projects />;
  if (route[0] === "p" && route[1]) {
    page = route[2] === "s" && route[3] ? <SessionView project={route[1]} id={route[3]} /> : <ProjectView id={route[1]} tab={route[2] ?? "sessions"} />;
  }
  return (
    <div className="shell">
      <header className="top">
        <a href="#/" className="brand">
          OpenBase
        </a>
        <button
          type="button"
          className="quiet"
          onClick={() => {
            auth.clear();
            setSignedIn(false);
          }}
        >
          Sign out
        </button>
      </header>
      <main>{page}</main>
    </div>
  );
}

function SignIn({ onDone }: { onDone: () => void }) {
  const [key, setKey] = useState("");
  const [error, setError] = useState<string>();
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    auth.set(key.trim());
    try {
      await api.projects();
      onDone();
    } catch (err) {
      auth.clear();
      setError(err instanceof Error && err.message ? err.message : "That key was not accepted");
    }
  };
  return (
    <div className="signin">
      <form onSubmit={submit}>
        <h1>OpenBase</h1>
        <p className="muted">Sign in with the operator admin key (OPENBASE_ADMIN_KEY). It stays in this tab only.</p>
        <label>
          Admin key
          <input type="password" autoComplete="off" value={key} onChange={(e) => setKey(e.target.value)} autoFocus />
        </label>
        {error && <p className="error">{error}</p>}
        <button type="submit" disabled={!key.trim()}>
          Sign in
        </button>
      </form>
    </div>
  );
}
