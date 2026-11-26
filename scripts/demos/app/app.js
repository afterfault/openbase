// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

document.getElementById("signup").addEventListener("submit", (e) => {
  e.preventDefault();
  e.target.hidden = true;
  document.getElementById("thanks").hidden = false;
});
// A bug for check_page to find: this endpoint does not exist yet.
fetch("/api/plans").then((r) => r.json()).catch((err) => console.error("could not load plans:", err.message));
