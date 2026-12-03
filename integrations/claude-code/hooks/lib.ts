// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Pure helpers for the OpenBase mod: nothing here touches the engine.

/** The tool name of an OpenBase MCP tool, from this plugin or from `openbase connect`. */
const TOOL = /^mcp__(?:plugin_openbase_openbase|openbase)__([a-z_]+)$/

export function openbaseTool(name: string): string | undefined {
  return TOOL.exec(name)?.[1]
}

/** Which install a tool name comes from: the plugin's or `openbase connect`'s. */
export function toolSource(name: string): 'plugin' | 'connect' | undefined {
  if (name.startsWith('mcp__plugin_openbase_openbase__')) return 'plugin'
  if (name.startsWith('mcp__openbase__')) return 'connect'
  return undefined
}

/** True when both installs list their tools: each tool would show twice. */
export function hasClash(names: readonly string[]): boolean {
  let plugin = false
  let connect = false
  for (const n of names) {
    const s = toolSource(n)
    if (s === 'plugin') plugin = true
    if (s === 'connect') connect = true
  }
  return plugin && connect
}

const FRONTEND = /\.(tsx|jsx|vue|svelte|astro|html?|css|scss|sass|less|styl|mdx)$/i
const NOT_UI = /(^|[/\\])(node_modules|dist|build|\.next)[/\\]|\.(test|spec|stories)\.[a-z]+$/i

/** True for a file whose change shows in a browser. */
export function isFrontendFile(path: unknown): path is string {
  return typeof path === 'string' && FRONTEND.test(path) && !NOT_UI.test(path)
}

/** The file a file-editing tool call names, if any. */
export function editedFile(tool: string, input: unknown): string | undefined {
  if (!['Edit', 'Write', 'MultiEdit', 'NotebookEdit'].includes(tool)) return undefined
  if (typeof input !== 'object' || input === null) return undefined
  const rec = input as Record<string, unknown>
  const p = rec.file_path ?? rec.notebook_path
  return typeof p === 'string' ? p : undefined
}

type Block = { type?: unknown; text?: unknown; data?: unknown; mimeType?: unknown; source?: unknown }

/** Every content block in a tool result, however the engine wrapped it. */
export function blocks(result: unknown, depth = 0): Block[] {
  if (depth > 4 || result === null || typeof result !== 'object') return []
  if (Array.isArray(result)) return result.flatMap(r => blocks(r, depth + 1))
  const rec = result as Record<string, unknown>
  if (typeof rec.type === 'string') return [rec as Block]
  for (const k of ['content', 'result', 'output']) {
    if (k in rec) return blocks(rec[k], depth + 1)
  }
  return []
}

/** The text of a tool result, its text blocks joined. */
export function resultText(result: unknown): string {
  if (typeof result === 'string') return result
  return blocks(result)
    .map(b => (b.type === 'text' && typeof b.text === 'string' ? b.text : ''))
    .filter(Boolean)
    .join('\n')
}

/** The first image in a tool result, as base64 with its type. */
export function resultImage(result: unknown): { data: string; mimeType: string } | undefined {
  for (const b of blocks(result)) {
    if (b.type !== 'image') continue
    // MCP shape {data, mimeType}, or the API shape the tool.call hook sees:
    // {source: {type: 'base64', media_type, data}}.
    if (typeof b.data === 'string' && b.data.length > 0) {
      return { data: b.data, mimeType: typeof b.mimeType === 'string' ? b.mimeType : 'image/jpeg' }
    }
    const src = b.source as Record<string, unknown> | undefined
    if (src && typeof src === 'object' && src.type === 'base64' && typeof src.data === 'string' && src.data.length > 0) {
      return { data: src.data, mimeType: typeof src.media_type === 'string' ? src.media_type : 'image/jpeg' }
    }
  }
  return undefined
}

export type SessionChange = { id: string; status: 'running' | 'released' }

/** The session tools whose result text names the session they made current or ended. */
const SESSION_TOOLS = new Set(['session_create', 'session_use', 'session_release'])

/**
 * Which session a tool call made current, or ended. The text is read only for
 * the session tools, which print "session ID running (now current ...)",
 * "session ID is now current" or "session ID released (...)": other tools'
 * text (a snapshot, an extract, console logs) comes from the page, and page
 * content must never move the session. Otherwise the call's own sessionId
 * argument names it.
 */
export function sessionChange(tool: string, input: unknown, text: string): SessionChange | undefined {
  if (SESSION_TOOLS.has(tool)) {
    let m = /^session (\S+) \S+ \(now current/.exec(text) ?? /^session (\S+) is now current/.exec(text)
    if (m) return { id: m[1]!, status: 'running' }
    m = /^session (\S+) released/.exec(text)
    if (m) return { id: m[1]!, status: 'released' }
  }
  if (tool !== 'sessions_list' && typeof input === 'object' && input !== null) {
    const id = (input as Record<string, unknown>).sessionId
    if (typeof id === 'string' && /^[\w-]{4,80}$/.test(id) && tool !== 'session_release') {
      return { id, status: 'running' }
    }
  }
  return undefined
}

/** Parses the lines a child printed so far; keeps the unfinished tail. */
export function splitLines(buffer: string, chunk: string): { lines: string[]; rest: string } {
  const all = (buffer + chunk).split('\n')
  const rest = all.pop() ?? ''
  return { lines: all.filter(l => l.trim() !== ''), rest }
}

/** An SVG that shows one JPEG frame, for surfaces that draw SVG. */
export function frameSvg(jpeg: string, width: number, height: number): string {
  return (
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${width} ${height}" width="${width}" height="${height}">` +
    `<image href="data:image/jpeg;base64,${jpeg}" width="${width}" height="${height}"/></svg>`
  )
}

/** Cuts text to n columns with an ellipsis. */
export function cut(text: string, n: number): string {
  if (n <= 1) return ''
  return text.length <= n ? text : text.slice(0, n - 1) + '…'
}

/** The words for an activity event the pane shows as the agent's action. */
export function actionOf(type: string, data: Record<string, unknown>): string | undefined {
  const tool = typeof data.tool === 'string' ? data.tool.replace(/_/g, ' ') : ''
  switch (type) {
    case 'step.started':
      return tool ? `${tool}…` : undefined
    case 'step.finished':
      if (!tool) return undefined
      if (data.ok === false) return `${tool} failed${typeof data.errorCode === 'string' ? ` (${data.errorCode})` : ''}`
      return `${tool} done`
    case 'dialog.opened':
      return 'a dialog is open'
    case 'hold.created':
      return 'an action waits for approval'
    case 'session.expiring':
      return 'the session ends soon'
  }
  return undefined
}

const filled = (v: unknown): v is string => typeof v === 'string' && v.trim() !== ''

/**
 * Process environment for the openbase CLI, in the order .mcp.json gives the
 * MCP server (`${OPENBASE_URL:-${user_config.server_url}}`): a non-empty
 * OPENBASE_URL or OPENBASE_API_KEY in the shell wins, since children inherit
 * it; else the plugin's option, when set. So the pane and the tools always
 * talk to the same server with the same key.
 */
export function cliEnv(
  options: Readonly<Record<string, unknown>>,
  shell: { OPENBASE_URL?: string; OPENBASE_API_KEY?: string },
): Record<string, string> {
  const env: Record<string, string> = {}
  const url = options.server_url
  const key = options.api_key
  if (!filled(shell.OPENBASE_URL) && filled(url)) env.OPENBASE_URL = url.trim()
  if (!filled(shell.OPENBASE_API_KEY) && filled(key)) env.OPENBASE_API_KEY = key.trim()
  return env
}

/** Hides link tokens (`token=`, `live=`) in text shown to a person, such as a dial error that quotes its URL. */
export function redact(text: string): string {
  return text.replace(/([?&](?:token|live)=)[^&\s"'<>]+/gi, '$1…')
}

/** An openbase b command that opens or reads a page, in a shell command line. */
const CLI_CHECK = /(?:^|[\s;&|(`'"/\\])openbase(?:\.exe)?['"]?\s+b\s(?:[^\n;&|]*?\s)?(?:goto|snapshot|screenshot|text|console|network|diff|chain|responsive)(?:\s|$)/

/** True when a shell tool call checks a page with the openbase b CLI. */
export function cliBrowserCheck(tool: string, input: unknown): boolean {
  if (tool !== 'Bash' && tool !== 'PowerShell') return false
  const command = (input as { command?: unknown } | null)?.command
  return typeof command === 'string' && CLI_CHECK.test(command)
}
