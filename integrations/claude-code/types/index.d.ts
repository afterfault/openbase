// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

/** The session the OpenBase pane and status line follow. Tokens are never stored. */
export type Current = { id: string; status: 'running' | 'ended' }

declare module 'claude-code' {
  interface PluginState {
    openbase: { current: Shaped<Current | null> }
  }
}
