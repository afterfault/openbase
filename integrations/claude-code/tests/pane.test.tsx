import { expect, mock, test } from 'claude-code/testing'
import type { TestBody } from 'claude-code/testing'

type On = Parameters<TestBody>[1]

const PANE = {
  plugin: 'openbase',
  component: 'Pane',
  requestId: 'openbase',
  props: {
    title: 'OpenBase',
    isFocused: false,
    bodyColumns: 80,
    placement: 'dock',
    scroll: { offset: 0, bodyRows: 24 },
    view: {},
  },
} as const

const ran = (stdout: string, exitCode = 0) => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

const STATUS = JSON.stringify({
  url: 'http://127.0.0.1:8080',
  reachable: true,
  sessions: [{ id: 'sess-1', projectId: 'p1', status: 'RUNNING', createdAt: '2026-11-30T00:00:00Z', dashboardUrl: 'http://127.0.0.1:8080/dashboard/#/p/p1/s/sess-1' }],
})
const CONTROL = JSON.stringify({ token: 'ctl-secret', viewerUrl: 'http://127.0.0.1:8080/live/sess-1?token=ctl-secret', expiresAt: '2099-01-01T00:00:00Z' })
const ONE_CELL = 'gCUAAAAA/wD/AAAA'

type Seen = { spawned: string[][]; runs: string[][]; fetches: { url: string; headers: Record<string, string>; body: string }[]; sets: string[] }

type Over = {
  run?: (argv: readonly string[]) => string | undefined
  open?: (id: string) => void
  toolResult?: unknown
}

function engine(on: On, over: Over = {}): Seen {
  const seen: Seen = { spawned: [], runs: [], fetches: [], sets: [] }
  on('command.register', () => ({ value: { command: 'openbase' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.status', () => ({ value: undefined }))
  on('ui.open', (_, e) => {
    over.open?.(e.id)
    return { value: { isPlaced: true } }
  })
  on('ui.blit', () => ({ value: {} }))
  on('tool.list', () => ({ value: [] }))
  on('tool.call', () => ({
    result: over.toolResult ?? { content: [{ type: 'text', text: 'session sess-1 RUNNING (now current on this connection), expires in 30m' }] },
  }))
  on('process.run', (_, e) => {
    seen.runs.push([...e.argv])
    const own = over.run?.(e.argv)
    if (own !== undefined) return ran(own)
    if (e.argv.includes('status')) return ran(STATUS)
    if (e.argv.includes('--control')) return ran(CONTROL)
    return ran('', 1)
  })
  on('http.fetch', (_, e) => {
    seen.fetches.push({ url: e.url, headers: { ...(e.init?.headers ?? {}) }, body: String(e.init?.body ?? '') })
    return { value: { status: 200, ok: true, headers: {}, text: '{"holder":"human"}' } }
  })
  on('state.set', (_, e, next) => {
    seen.sets.push(JSON.stringify(e))
    return next(e)
  })
  on('process.spawn', async function* (_, e) {
    seen.spawned.push([...e.argv])
    const line = (v: unknown) => ({ stream: 'stdout' as const, text: JSON.stringify(v) + '\n' })
    yield line({ type: 'hello', sessionId: 'sess-1', server: 'http://127.0.0.1:8080', graphics: '' })
    yield line({ type: 'ready', viewerUrl: 'http://127.0.0.1:8080/live/sess-1?token=view-secret', expiresAt: '2099-01-01T00:00:00Z' })
    yield line({ type: 'event', event: { seq: 1, type: 'navigation', data: { url: 'https://example.com/', title: 'Example Domain' } } })
    yield line({ type: 'event', event: { seq: 2, type: 'step.started', data: { stepId: 's1', tool: 'click', args: {} } } })
    yield line({ type: 'frame', width: 1280, height: 800, cols: 1, rows: 1, cells: ONE_CELL, jpeg: '/9j/AAAA' })
    return { value: { code: 0, signal: null } }
  })
  return seen
}

test('the pane shows the live page and hands control over', async ($, on) => {
  const clock = mock.clock(on)
  const seen = engine(on)
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  await $.tool.call({ tool: 'mcp__plugin_openbase_openbase__session_create' })

  for (const surface of ['terminal', 'desktop'] as const) {
    const ui = await $.ui.mount({ ...PANE, surface })
    await clock.advance(1000)
    await ui.redraw()

    expect((await ui.find({ type: 'Text', text: /Example Domain/ }))?.text).toContain('https://example.com/')
    expect((await ui.find({ type: 'Text', text: /Agent: click/ }))).toBeDefined()
    if (surface === 'terminal') expect(await ui.find({ type: 'Raster', key: 'frame' })).toBeDefined()
    else expect(await ui.find({ type: 'Svg' })).toBeDefined()
    expect(seen.spawned[0]?.slice(0, 4)).toEqual(['openbase', 'embed', 'watch', 'sess-1'])

    if (surface === 'terminal') {
      await ui.press({ key: 'take' })
      expect(seen.runs.some(a => a.includes('--control'))).toBe(true)
      const post = seen.fetches.at(-1)
      expect(post?.url).toBe('http://127.0.0.1:8080/live/sess-1/control')
      expect(post?.headers['x-openbase-embed-token']).toBe('ctl-secret')
      expect(JSON.parse(post?.body ?? '{}').holder).toBe('human')
      await ui.redraw()
      expect(await ui.find({ type: 'Button', key: 'give' })).toBeDefined()
      await ui.press({ key: 'give' })
      expect(JSON.parse(seen.fetches.at(-1)?.body ?? '{}').holder).toBe('agent')
    }
    await ui.unmount()
  }
  expect(seen.sets.length).toBeGreaterThan(0)
  for (const s of seen.sets) {
    expect(s).not.toContain('secret')
  }
})

test('the pane never opens unasked, and /openbase view opens it', async ($, on) => {
  mock.clock(on)
  const opens: string[] = []
  engine(on, { open: id => opens.push(id) })
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  await $.tool.call({ tool: 'mcp__plugin_openbase_openbase__session_create' })
  expect(opens).toEqual([])
  const r = await $.command.run({
    command: 'openbase',
    args: 'view',
    origin: { kind: 'composer' },
    presentation: { isFullscreen: false, columns: 120 },
  })
  expect(opens).toEqual(['openbase'])
  expect(r.text).toContain('sess-1')
})

test('with no session the pane says how to get one', async ($, on) => {
  mock.clock(on)
  engine(on)
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  const ui = await $.ui.mount({ ...PANE, surface: 'desktop' })
  expect((await ui.find({ type: 'Text' }))?.text).toBe('No OpenBase session yet.')
  await ui.unmount()
})

test('a screenshot gets a picture under its tool row', async ($, on) => {
  const clock = mock.clock(on)
  const FRAME = JSON.stringify({ type: 'frame', width: 640, height: 400, cols: 1, rows: 1, cells: ONE_CELL, jpeg: '/9j/AAAA' })
  const seen = engine(on, {
    run: argv => (argv.includes('frame') ? FRAME : undefined),
    toolResult: { content: [{ type: 'image', data: 'iVBORw0KGgo=', mimeType: 'image/png' }] },
  })
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  await $.tool.call({ tool: 'mcp__plugin_openbase_openbase__screenshot', tool_use_id: 'tu-1' })
  await clock.advance(10)
  expect(seen.runs.some(a => a.includes('frame'))).toBe(true)

  for (const surface of ['terminal', 'desktop'] as const) {
    const ui = await $.ui.mount({
      plugin: 'openbase',
      surface,
      component: 'ToolUse',
      props: {
        tool_use_id: 'tu-1',
        tool: 'mcp__plugin_openbase_openbase__screenshot',
        input: {},
        isRunning: false,
        isErrored: false,
        isInterrupted: false,
      },
    })
    if (surface === 'terminal') expect(JSON.stringify(await ui.drawn())).toContain('"key":"shot-tu-1"')
    else expect(await ui.find({ type: 'Svg' })).toBeDefined()
    await ui.unmount()
  }
})
