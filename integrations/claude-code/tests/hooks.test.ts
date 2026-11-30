import { expect, mock, test } from 'claude-code/testing'
import type { TestBody } from 'claude-code/testing'
import { resultImage } from '../hooks/lib'

type On = Parameters<TestBody>[1]

const UP = JSON.stringify({
  url: 'http://127.0.0.1:8080',
  reachable: true,
  sessions: [{ id: 'sess-1', projectId: 'p1', status: 'RUNNING', createdAt: '2026-11-30T00:00:00Z', dashboardUrl: 'http://127.0.0.1:8080/dashboard/#/p/p1/s/sess-1' }],
})
const DOWN = JSON.stringify({ url: 'http://127.0.0.1:8080', reachable: false, error: 'connection refused', sessions: [] })

const ran = (stdout: string, exitCode = 0) => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

function engine(on: On, status: string) {
  on('command.register', () => ({ value: { command: 'openbase' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.status', () => ({ value: undefined }))
  on('process.run', () => ran(status))
  on('tool.call', () => ({ result: {} }))
  on('tool.list', () => ({ value: [] }))
}

test('SessionStart adds one line when OpenBase answers, with the live link', async ($, on) => {
  mock.clock(on)
  engine(on, UP)
  on('classic.SessionStart', () => ({}))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  const r = await $.classic.SessionStart({ source: 'startup' })
  expect(r.additionalContext?.length).toBe(1)
  expect(r.additionalContext?.[0]).toContain('OpenBase is reachable at http://127.0.0.1:8080')
  expect(r.additionalContext?.[0]).toContain('/dashboard/#/p/p1/s/sess-1')
})

test('SessionStart adds nothing when OpenBase is down', async ($, on) => {
  mock.clock(on)
  engine(on, DOWN)
  on('classic.SessionStart', () => ({}))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  const r = await $.classic.SessionStart({ source: 'startup' })
  expect(r.additionalContext ?? []).toEqual([])
})

const edit = (file_path: string) => ({
  tool_name: 'Edit',
  tool_input: { file_path, old_string: 'a', new_string: 'b' },
  tool_response: {},
  tool_use_id: 'tu-' + file_path,
})

test('an edit to a frontend file nudges once a turn; other files never', async ($, on) => {
  mock.clock(on)
  engine(on, UP)
  on('classic.PostToolUse', () => ({}))
  on('turn.start', (_, e) => ({ turnId: e.turnId }))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  await $.turn.start({ text: 'fix the navbar', turnId: 't1' })

  const go = (await $.classic.PostToolUse(edit('/app/src/go.go'))).additionalContext ?? []
  expect(go).toEqual([])
  const first = (await $.classic.PostToolUse(edit('/app/src/Navbar.tsx'))).additionalContext ?? []
  expect(first.length).toBe(1)
  expect(first[0]).toContain('verify-ui-change')
  const second = (await $.classic.PostToolUse(edit('/app/src/nav.css'))).additionalContext ?? []
  expect(second).toEqual([])

  await $.turn.start({ text: 'and the footer', turnId: 't2' })
  const next = (await $.classic.PostToolUse(edit('/app/src/Footer.vue'))).additionalContext ?? []
  expect(next.length).toBe(1)
})

test('the Stop check is off by default', async ($, on) => {
  mock.clock(on)
  engine(on, UP)
  on('classic.PostToolUse', () => ({}))
  on('classic.Stop', () => ({}))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  await $.classic.PostToolUse(edit('/app/src/Navbar.tsx'))
  const r = await $.classic.Stop({ stop_hook_active: false })
  expect(r.block).toBeUndefined()
})

test('with requireBrowserCheck, Stop asks for a browser check until one runs', { options: { requireBrowserCheck: true } }, async ($, on) => {
  mock.clock(on)
  engine(on, UP)
  on('classic.PostToolUse', () => ({}))
  on('classic.Stop', () => ({}))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })

  await $.classic.PostToolUse(edit('/app/src/Navbar.tsx'))
  const blocked = await $.classic.Stop({ stop_hook_active: false })
  expect(blocked.block).toContain('/app/src/Navbar.tsx')
  expect((await $.classic.Stop({ stop_hook_active: false })).block).toBeUndefined()

  await $.classic.PostToolUse(edit('/app/src/Navbar.tsx'))
  expect((await $.classic.Stop({ stop_hook_active: true })).block).toBeUndefined()

  await $.classic.PostToolUse(edit('/app/src/Navbar.tsx'))
  await $.tool.call({ tool: 'mcp__plugin_openbase_openbase__check_page', url: 'http://localhost:3000' })
  expect((await $.classic.Stop({ stop_hook_active: false })).block).toBeUndefined()
})

test('a screenshot result yields its image in either block shape', async () => {
  const mcp = [{ type: 'text', text: 'saved: x' }, { type: 'image', data: 'AAAA', mimeType: 'image/png' }]
  expect(resultImage(mcp)).toEqual({ data: 'AAAA', mimeType: 'image/png' })
  const api = [{ type: 'text', text: 'saved: x' }, { type: 'image', source: { type: 'base64', media_type: 'image/jpeg', data: '/9j/' } }]
  expect(resultImage(api)).toEqual({ data: '/9j/', mimeType: 'image/jpeg' })
  expect(resultImage([{ type: 'text', text: 'no picture' }])).toBe(undefined)
})
