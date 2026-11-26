// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { type FormEvent, useState } from "react";
import { api } from "./api";
import { Empty, ErrorLine, useData, when } from "./ui";

export function Projects() {
  const { data, error, reload } = useData(api.projects, [], 10_000);
  const [name, setName] = useState("");
  const [failed, setFailed] = useState<string>();
  const create = async (e: FormEvent) => {
    e.preventDefault();
    try {
      const p = await api.createProject(name.trim());
      setName("");
      await reload();
      location.hash = "#/p/" + p.id + "/keys";
    } catch (err) {
      setFailed(err instanceof Error ? err.message : String(err));
    }
  };
  return (
    <section>
      <div className="head">
        <h1>Projects</h1>
        <form className="inline" onSubmit={create}>
          <input placeholder="New project name" value={name} onChange={(e) => setName(e.target.value)} maxLength={100} />
          <button type="submit" disabled={!name.trim()}>
            Create
          </button>
        </form>
      </div>
      <ErrorLine error={error ?? failed} />
      {data && data.length === 0 && <Empty>No projects yet.</Empty>}
      {data && data.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>Live sessions</th>
              <th>Concurrency</th>
              <th>Created</th>
              <th>ID</th>
            </tr>
          </thead>
          <tbody>
            {data.map((p) => (
              <tr key={p.id} className="link" onClick={() => (location.hash = "#/p/" + p.id + "/sessions")}>
                <td>
                  <a href={"#/p/" + p.id + "/sessions"}>{p.name}</a>
                </td>
                <td className="num">{p.liveSessions ?? 0}</td>
                <td className="num">{p.concurrency}</td>
                <td>{when(p.createdAt)}</td>
                <td className="mono muted">{p.id}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}
