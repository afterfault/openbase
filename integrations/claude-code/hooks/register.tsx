import { atom, read, update } from 'claude-code'
import type { Elements, PluginOptions, Register } from 'claude-code'

import type { Current } from '../types'
import {
  actionOf,
  cliEnv,
  cut,
  editedFile,
  frameSvg,
  hasClash,
  isFrontendFile,
  openbaseTool,
  resultImage,
  resultText,
  sessionChange,
  splitLines,
} from './lib'

const PANE = 'openbase'
const CLI = 'openbase'
const HEADER_ROWS = 3
const CARD = { cols: 56, rows: 14 }

/** The session the pane and the status line follow. No token is kept here. */
const current = atom({ plugin: 'openbase', key: 'current' } as const, null, { shape: 'current-1' })

type Frame = {
  page?: string
  width: number
  height: number
  cols?: number
  rows?: number
  cells?: string
  png?: string
  jpeg?: string
}

type Live = {
  url: string
  title: string
  action: string
  holder: 'agent' | 'human'
  ended?: string
  error?: string
  /** The view link the watcher minted: shown as "Open in browser", never written down. */
  viewerUrl?: string
  server?: string
}

type Watch = { id: string; cols: number; rows: number; png: boolean; gen: number; stop: () => void }

type Status = {
  url?: string
  reachable: boolean
  error?: string
  sessions: { id: string; status: string; dashboardUrl: string }[]
}

const asText = (v: unknown) => (typeof v === 'string' ? v : '')

/** Surfaces link https: and http://localhost only, so a loopback address is written as localhost. */
const linkable = (url: string) => url.replace(/^http:\/\/(?:127\.0\.0\.1|\[::1\])(?=[:/]|$)/, 'http://localhost')

export const register: Register = (on, options: PluginOptions) => {
  const env = cliEnv(options)
  const requireCheck = options.requireBrowserCheck === true

  type Api = {
    redraw: (force?: boolean) => void
    cli: (args: string[], stdin?: string, timeoutMs?: number) => Promise<{ exitCode: number; stdout: string; stderr: string }>
    readStatus: () => Promise<Status>
    refreshStatus: () => Promise<void>
    soonStatus: () => void
    stopWatch: () => void
    want: (id: string, cols: number, rows: number) => void
    setHolder: (holder: 'human' | 'agent') => Promise<string>
    openPane: () => Promise<string>
    card: (id: string, data: string) => void
  }
  let api: Api | undefined
  let gen = 0
  let watch: Watch | undefined
  let frame: Frame | undefined
  let live: Live = { url: '', title: '', action: '', holder: 'agent' }
  let graphics = ''
  let wanted: { cols: number; rows: number } | undefined
  let lastRender = 0
  let lastTerminalRender = 0
  let lastRemoteRender = 0
  let lastInvalidate = 0
  let restartTimer: { cancel: () => void } | undefined
  let control: { token: string; viewerUrl: string; until: number; id: string } | undefined
  let nudged = false
  let clashTold = false
  const pending = new Set<string>()
  const cards = new Map<string, Frame>()
  let statusTimer: { cancel: () => void } | undefined
  let dashboard = ''

  const now = () => Date.now()

  on('session.start', async ($, e, next) => {
    const redraw = (force = false) => {
      const t = now()
      if (!force && t - lastInvalidate < 250) return
      lastInvalidate = t
      $.ui.invalidate('ui.render')
    }

    async function cli(args: string[], stdin?: string, timeoutMs = 15000) {
          return $.process.run([CLI, ...args], { env, stdin, timeoutMs })
    }

    async function readStatus(): Promise<Status> {
      try {
        const r = await cli(['embed', 'status', '--json'], undefined, 10000)
        const st = JSON.parse(r.stdout) as Status
        return { ...st, sessions: Array.isArray(st.sessions) ? st.sessions : [] }
      } catch (err) {
        return { reachable: false, error: String(err), sessions: [] }
      }
    }

    async function refreshStatus() {
          const st = await readStatus()
      const cur = await read($, current)
      if (!st.reachable) {
        $.ui.status('not reachable (run openbase up)')
        return
      }
      const mine = cur ? st.sessions.find(s => s.id === cur.id) : undefined
      if (cur && !mine && cur.status === 'running') {
        await update($, current, () => ({ ...cur, status: 'ended' }))
      }
      if (mine) {
        dashboard = mine.dashboardUrl
        const who = live.holder === 'human' ? ' · you have control' : ''
        $.ui.status(`session ${mine.id.slice(0, 8)} running${who} · ${mine.dashboardUrl}`)
      } else if (st.sessions.length > 0) {
        $.ui.status(`ready · ${st.sessions.length} running · ${st.sessions[0]!.dashboardUrl}`)
      } else {
        $.ui.status('ready, no session')
      }
    }

    const soonStatus = () => {
      statusTimer?.cancel()
      statusTimer = $.clock.after(800, () => void refreshStatus())
    }

    function stopWatch() {
      watch?.stop()
      watch = undefined
    }

    function onLine(w: Watch, line: string) {
      let msg: Record<string, unknown>
      try {
        msg = JSON.parse(line) as Record<string, unknown>
      } catch {
        return
      }
      if (w.gen !== gen) return
      switch (msg.type) {
        case 'hello': {
          graphics = asText(msg.graphics)
          live.server = asText(msg.server) || live.server
          if (graphics && !w.png) scheduleRestart(0)
          break
        }
        case 'ready':
          live.viewerUrl = asText(msg.viewerUrl) || live.viewerUrl
          live.error = undefined
          redraw(true)
          break
        case 'pages': {
          const first = Array.isArray(msg.pages) ? (msg.pages[0] as Record<string, unknown> | undefined) : undefined
          if (first && !live.url) {
            live.url = asText(first.url)
            live.title = asText(first.title)
            redraw()
          }
          break
        }
        case 'event': {
          const ev = (msg.event ?? {}) as { type?: string; data?: Record<string, unknown> }
          const data = ev.data ?? {}
          const type = ev.type ?? ''
          if (type === 'navigation' || type === 'tab.activated') {
            if (asText(data.url)) live.url = asText(data.url)
            if (type === 'navigation' || asText(data.title)) live.title = asText(data.title)
          }
          if (type === 'control.changed') {
            live.holder = data.holder === 'human' ? 'human' : 'agent'
            soonStatus()
          }
          if (type === 'session.ended') live.ended = 'ended'
          const act = actionOf(type, data)
          if (act) live.action = act
          redraw()
          break
        }
        case 'frame':
          frame = msg as unknown as Frame
          void showFrame()
          break
        case 'error':
          live.error = asText(msg.message)
          redraw()
          break
        case 'end':
          if (msg.reason !== 'stopped') live.ended = asText(msg.reason) || 'ended'
          redraw(true)
          soonStatus()
          break
      }
    }

    async function showFrame() {
      if (!frame) return
      const t = now()
      if (t - lastRemoteRender < 10000) redraw()
      if (t - lastTerminalRender > 10000) return
      if (graphics && frame.png) {
        const r = await $.ui.blit({ requestId: PANE, key: 'frame', source: { png: frame.png } })
        if (r.deny) redraw()
      } else if (frame.cells && frame.cols && frame.rows) {
        const r = await $.ui.blit({ requestId: PANE, key: 'frame', cells: frame.cells, columns: frame.cols, rows: frame.rows })
        if (r.deny) redraw()
      }
    }

    function startWatch(id: string, cols: number, rows: number) {
          stopWatch()
      gen += 1
      const png = graphics !== ''
      const argv = [CLI, 'embed', 'watch', id, '--cells', `${cols}x${rows}`, '--jpeg', '640', '--fps', '4']
      if (png) argv.push('--png', String(Math.min(1280, cols * 10)))
      const stream = $.process.spawn({ argv, env })
      const w: Watch = {
        id,
        cols,
        rows,
        png,
        gen,
        stop: () => {
          void stream.return(undefined as never).catch(() => undefined)
        },
      }
      watch = w
      live = { url: '', title: '', action: '', holder: live.holder, server: live.server, viewerUrl: live.viewerUrl }
      $.clock.after(0, () => {
        void (async () => {
          let out = ''
          let errText = ''
          try {
            for await (const chunk of stream) {
              if (w.gen !== gen) break
              if (chunk.stream === 'stderr') {
                errText = (errText + chunk.text).slice(-2000)
                continue
              }
              const { lines, rest } = splitLines(out, chunk.text)
              out = rest
              for (const line of lines) onLine(w, line)
            }
            const res = await stream.result.catch(() => undefined)
            if (w.gen === gen && res && res.code !== 0 && res.code !== null) {
              const why = errText.trim().split('\n').pop() ?? ''
              live.error = /usage: openbase embed token/.test(errText)
                ? 'This openbase CLI has no "embed watch": update it to the version of your server.'
                : why || `openbase embed watch exited ${res.code}`
              watch = undefined
              redraw(true)
            }
          } catch (err) {
            if (w.gen === gen) {
              live.error = /ENOENT|not found/i.test(String(err))
                ? 'The openbase CLI is not on PATH: install it (see docs/claude-code.md).'
                : String(err)
              watch = undefined
              redraw(true)
            }
          }
        })()
      })
    }

    function scheduleRestart(delay = 600) {
      restartTimer?.cancel()
      restartTimer = $.clock.after(delay, () => {
        void (async () => {
          const cur = await read($, current)
          if (!cur || cur.status !== 'running' || !wanted) return
          startWatch(cur.id, wanted.cols, wanted.rows)
        })()
      })
    }

    /** Called while drawing: makes the watcher follow id at this size. */
    function want(id: string, cols: number, rows: number) {
      wanted = { cols, rows }
      if (!watch || watch.id !== id) {
        if (!restartTimer || watch) scheduleRestart(watch ? 600 : 0)
        return
      }
      if (watch.cols !== cols || watch.rows !== rows) scheduleRestart(600)
    }

    async function controlToken(id: string) {
      if (control && control.id === id && control.until - now() > 60_000) return control
      const r = await cli(['embed', 'token', id, '--control', '--ttl', '15m', '--json'])
      if (r.exitCode !== 0) throw new Error(r.stderr.trim().split('\n').pop() || 'could not mint a control token')
      const t = JSON.parse(r.stdout) as { token: string; viewerUrl: string; expiresAt: string }
      control = { id, token: t.token, viewerUrl: t.viewerUrl, until: Date.parse(t.expiresAt) || now() + 600_000 }
      return control
    }

    // The session to follow: the one this conversation used, or else (after
    // /clear, or a session started elsewhere) the server's first running one.
    async function follow(): Promise<{ cur: Current | null; reachable: boolean }> {
      const cur = await read($, current)
      if (cur && cur.status === 'running') return { cur, reachable: true }
      const st = await readStatus()
      const first = st.reachable ? st.sessions[0] : undefined
      if (!first) return { cur, reachable: st.reachable }
      const adopted: Current = { id: first.id, status: 'running' }
      await update($, current, () => adopted)
      return { cur: adopted, reachable: true }
    }

    async function setHolder(holder: 'human' | 'agent'): Promise<string> {
      const { cur } = await follow()
      if (!cur || cur.status !== 'running') return 'No OpenBase session is running.'
      try {
        const c = await controlToken(cur.id)
        const base = (live.server || (await readStatus()).url || 'http://127.0.0.1:8080').replace(/\/+$/, '')
        const res = await $.http.fetch(`${base}/live/${encodeURIComponent(cur.id)}/control`, {
          method: 'POST',
          headers: { 'content-type': 'application/json', 'x-openbase-embed-token': c.token },
          body: JSON.stringify({ holder, by: 'Claude Code' }),
        })
        if (!res.ok) {
          let why = res.text
          try {
            why = (JSON.parse(res.text) as { detail?: string; title?: string }).detail ?? why
          } catch {}
          return `OpenBase refused: ${cut(why, 200)}`
        }
        live.holder = holder
        redraw(true)
        soonStatus()
        return holder === 'human'
          ? 'You have control. The agent waits until you give it back; use "Open in browser" to act on the page.'
          : 'Control is back with the agent.'
      } catch (err) {
        return `Could not change control: ${String(err)}`
      }
    }

    async function openPane(): Promise<string> {
      const { cur, reachable } = await follow()
      if (!reachable) return 'OpenBase is not reachable. Start it with `openbase up`.'
      const r = await $.ui.open({ id: PANE, title: 'OpenBase', columns: 90 })
      if (!r.isPlaced) return `The OpenBase pane is open but not shown: ${r.reason}`
      return cur ? `Showing OpenBase session ${cur.id}.` : 'The OpenBase pane is open; it shows the browser once a session starts.'
    }


    function card(id: string, data: string) {
      $.clock.after(0, () => {
        void (async () => {
          try {
            const r = await cli(['embed', 'frame', '--cells', `${CARD.cols}x${CARD.rows}`, '--jpeg', '480', '--png', '640'], data, 20000)
            if (r.exitCode !== 0) return
            cards.set(id, JSON.parse(r.stdout) as Frame)
            while (cards.size > 24) cards.delete(cards.keys().next().value as string)
            $.ui.invalidate('ui.render')
          } catch {}
        })()
      })
    }

    api = { redraw, cli, readStatus, refreshStatus, soonStatus, stopWatch, want, setHolder, openPane, card }
    $.clock.after(0, () => void refreshStatus())
    // After /reload-plugins the previous load's /openbase can still be listed
    // for a moment, and registering again is refused; try again shortly.
    const command = async (tries: number): Promise<void> => {
      try {
        await $.command.register({
          name: 'openbase',
          description: 'OpenBase live browser: view (open the pane), close, status, take (take control), give (give it back)',
        })
      } catch (err) {
        if (tries > 1) $.clock.after(1000, () => void command(tries - 1))
        else $.ui.toast(`OpenBase: /openbase is not available (${err instanceof Error ? err.message : String(err)})`)
      }
    }
    await command(5)
    $.clock.every(5000, () => {
      if (watch && now() - lastRender > 15000) stopWatch()
    })
    return next(e)
  })

  on('command.run', { command: 'openbase' }, async ($, e) => {
    const arg = (e.args ?? '').trim().toLowerCase()
    switch (arg) {
      case '':
      case 'view':
      case 'open':
        return { text: await (api?.openPane() ?? 'OpenBase is not started yet.') }
      case 'close':
        api?.stopWatch()
        await $.ui.close({ id: PANE })
        return { text: 'OpenBase pane closed.' }
      case 'status': {
        if (!api) return { text: 'OpenBase is not started yet.' }
        const st = await api.readStatus()
        await api.refreshStatus()
        if (!st.reachable) return { text: `OpenBase is not reachable${st.error ? `: ${st.error}` : ''}. Start it with \`openbase up\`.` }
        const list = st.sessions.map(s => `  ${s.id}  ${s.dashboardUrl}`).join('\n')
        return { text: `OpenBase at ${st.url} answers; ${st.sessions.length} running session(s).${list ? `\n${list}` : ''}` }
      }
      case 'take':
      case 'control':
        return { text: await (api?.setHolder('human') ?? 'OpenBase is not started yet.') }
      case 'give':
      case 'give-back':
      case 'release':
        return { text: await (api?.setHolder('agent') ?? 'OpenBase is not started yet.') }
    }
    return { text: 'Usage: /openbase [view | close | status | take | give]' }
  })

  on('turn.start', async ($, e, next) => {
    if (!e.agentId) nudged = false
    return next(e)
  })

  on('tool.call', async ($, e, next) => {
    const name = openbaseTool(e.tool)
    if (!name) return next(e)
    const ran = await next(e)
    if (!clashTold) {
      clashTold = true
      const tools = await $.tool.list()
      if (hasClash(tools.map(t => t.name))) {
        $.ui.toast(
          'OpenBase tools are listed twice: from this plugin and from `openbase connect claude-code`. Run `openbase connect claude-code --remove`, or disable the plugin.',
        )
      }
    }
    if (['navigate', 'check_page', 'screenshot', 'snapshot', 'visual_compare', 'record_flow', 'extract'].includes(name)) {
      pending.clear()
    }
    if (ran.deny !== undefined) return ran
    const text = resultText(ran.result)
    const change = sessionChange(name, e, text)
    if (change) {
      const cur = await read($, current)
      if (change.status === 'released') {
        if (cur?.id === change.id) {
          await update($, current, () => ({ id: change.id, status: 'ended' }))
          api?.stopWatch()
          live.ended = 'released'
          api?.redraw(true)
        }
      } else if (!cur || cur.id !== change.id || cur.status !== 'running') {
        await update($, current, () => ({ id: change.id, status: 'running' }))
        live = { url: '', title: '', action: '', holder: 'agent' }
        frame = undefined
        api?.redraw(true)
      }
      api?.soonStatus()
    }
    if (name === 'screenshot' && !ran.isError) {
      const img = resultImage(ran.result)
      if (img) api?.card(e.tool_use_id, img.data)
    }
    return ran
  }).catch(($, e, next) => next(e))

  on('classic.SessionStart', async ($, e, next) => {
    const r = await next(e)
    if (!api) return r
    const st = await api.readStatus()
    if (!st.reachable) return r
    const first = st.sessions[0]
    const line =
      `OpenBase is reachable at ${st.url} with ${st.sessions.length} running browser session(s); its tools are the openbase MCP server's, and the openbase skills say when to use them.` +
      (first ? ` Live view: ${first.dashboardUrl}` : '')
    return { ...r, additionalContext: [...(r.additionalContext ?? []), line] }
  }).catch(($, e, next) => next(e))

  on('classic.PostToolUse', async ($, e, next) => {
    const r = await next(e)
    const file = editedFile(e.tool_name, e.tool_input)
    if (!isFrontendFile(file)) return r
    pending.add(file)
    if (nudged) return r
    nudged = true
    const line = `${file} is a frontend file. Before you call the change done, check it in a real browser: the openbase verify-ui-change skill opens the page, looks for console errors and layout problems, and takes a screenshot.`
    return { ...r, additionalContext: [...(r.additionalContext ?? []), line] }
  }).catch(($, e, next) => next(e))

  on('classic.Stop', async ($, e, next) => {
    const r = await next(e)
    if (!requireCheck || r.block || e.stop_hook_active || pending.size === 0) return r
    const files = [...pending].slice(0, 5).join(', ')
    pending.clear()
    return {
      ...r,
      block: `OpenBase browser check: you changed ${files} and did not open it in a browser since. Check it with the openbase verify-ui-change skill (or say why it cannot be checked), then finish.`,
    }
  }).catch(($, e, next) => next(e))

  on('ui.render', { component: 'Pane', requestId: PANE }, async ($, e) => {
    const els = $.ui.resolve(e)
    const { Box, Text, Button, Link } = els
    const pics = els as Partial<Elements['terminal'] & Elements['desktop']>
    const surface = e.surface
    const t = now()
    lastRender = t
    if (surface === 'terminal') lastTerminalRender = t
    else lastRemoteRender = t
    const cols = Math.max(20, e.props.bodyColumns)
    const rows = Math.max(HEADER_ROWS + 4, e.props.scroll.bodyRows)
    const cur = await read($, current)
    if (!cur) {
      return (
        <Box flexDirection="column">
          <Text>No OpenBase session yet.</Text>
          <Text dimColor>Ask Claude to open a page in OpenBase; the live browser shows here.</Text>
        </Box>
      )
    }
    if (cur.status !== 'running') {
      return (
        <Box flexDirection="column">
          <Text>Session {cur.id} has ended.</Text>
          <Text dimColor>The pane follows the next session Claude opens.</Text>
        </Box>
      )
    }
    const bodyRows = rows - HEADER_ROWS
    if (surface === 'terminal') api?.want(cur.id, cols, bodyRows)
    else if (!watch || watch.id !== cur.id) api?.want(cur.id, wanted?.cols ?? 80, wanted?.rows ?? 24)

    const human = live.holder === 'human'
    const href = human && control?.viewerUrl ? control.viewerUrl : live.viewerUrl
    const title = live.title || 'Untitled'
    const state = live.ended
      ? `session ${live.ended}`
      : human
        ? 'You have control; the agent waits'
        : live.action
          ? `Agent: ${live.action}`
          : 'Agent has control'
    const header = (
      <Box flexDirection="column">
        <Text bold>{cut(`${title} · ${live.url || 'about:blank'}`, cols)}</Text>
        <Box flexDirection="row" gap={2}>
          <Text dimColor>{cut(state, Math.max(10, cols - 40))}</Text>
          {human ? (
            <Button key="give" label="Give back" hotkey="g" onPress={() => void api?.setHolder('agent')} />
          ) : (
            <Button key="take" label="Take control" hotkey="t" onPress={() => void api?.setHolder('human')} />
          )}
          {href ? <Link href={linkable(href)} label="Open in browser" /> : null}
        </Box>
      </Box>
    )
    let body
    if (live.error) {
      body = <Text color="error">{live.error}</Text>
    } else if (!frame) {
      body = <Text dimColor>Waiting for the first frame…</Text>
    } else if (surface === 'terminal' && pics.Raster && pics.Image) {
      const { Image, Raster } = pics
      if (graphics && frame.png) {
        body = <Image key="frame" source={{ png: frame.png }} columns={Math.min(255, cols)} rows={Math.min(255, bodyRows)} alt={`${title} (live)`} />
      } else if (frame.cells && frame.cols && frame.rows && frame.cols <= cols && frame.rows <= bodyRows) {
        body = <Raster key="frame" columns={frame.cols} rows={frame.rows} cells={frame.cells} />
      } else {
        body = <Text dimColor>Resizing…</Text>
      }
    } else if (frame.jpeg && pics.Svg) {
      const { Svg } = pics
      const w = Math.min(640, frame.width)
      const tall = Math.round((frame.height * w) / frame.width)
      body = <Svg source={frameSvg(frame.jpeg, w, tall)} alt={`${title} (live)`} />
    } else {
      body = <Text dimColor>Waiting for the first frame…</Text>
    }
    return (
      <Box flexDirection="column">
        {header}
        {body}
      </Box>
    )
  })

  on('ui.render', { component: 'ToolUse' }, async ($, e, next) => {
    const row = await next(e)
    const card = cards.get(e.props.tool_use_id)
    if (!card || openbaseTool(e.props.tool) !== 'screenshot') return row
    const els = $.ui.resolve(e)
    const { Box } = els
    const pics = els as Partial<Elements['terminal'] & Elements['desktop']>
    let pic
    if (e.surface === 'terminal' && pics.Raster && pics.Image) {
      const { Image, Raster } = pics
      if (graphics && card.png) {
        pic = <Image key={`shot-${e.props.tool_use_id}`} source={{ png: card.png }} columns={CARD.cols} rows={CARD.rows} alt="screenshot" />
      } else if (card.cells && card.cols && card.rows) {
        pic = <Raster key={`shot-${e.props.tool_use_id}`} columns={card.cols} rows={card.rows} cells={card.cells} />
      }
    } else if (card.jpeg && pics.Svg) {
      const { Svg } = pics
      const w = Math.min(480, card.width)
      pic = <Svg source={frameSvg(card.jpeg, w, Math.round((card.height * w) / card.width))} alt="screenshot" />
    }
    if (!pic) return row
    return (
      <Box flexDirection="column" backgroundColor={e.surface === 'mobile' ? 'subtle' : undefined}>
        {row}
        {pic}
      </Box>
    )
  })
}
