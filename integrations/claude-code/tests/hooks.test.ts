// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { expect, mock, test } from 'claude-code/testing'
import type { TestBody } from 'claude-code/testing'
import { cliBrowserCheck, cliEnv, redact, resultImage } from '../hooks/lib'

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

function engine(on: On, status: string, shell: Record<string, string> = {}, runs: { env?: Record<string, string> }[] = []) {
  on('command.register', () => ({ value: { command: 'openbase' } }))
  on('env.get', (_, e) => ({ value: shell[e.name] }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.status', () => ({ value: undefined }))
  on('process.run', (_, e) => {
    runs.push({ env: e.init?.env ? { ...e.init.env } : undefined })
    return ran(status)
  })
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

test('with two sessions running, SessionStart gives no live link', async ($, on) => {
  mock.clock(on)
  const two = JSON.stringify({ ...JSON.parse(UP), sessions: [{ id: 'other-1', dashboardUrl: 'http://x/s/other-1' }, { id: 'sess-1', dashboardUrl: 'http://x/s/sess-1' }] })
  engine(on, two)
  on('classic.SessionStart', () => ({}))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  const r = await $.classic.SessionStart({ source: 'startup' })
  expect(r.additionalContext?.[0]).toContain('2 running')
  expect(r.additionalContext?.[0]).not.toContain('Live view')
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

test('a page checked with openbase b counts as the browser check', { options: { requireBrowserCheck: true } }, async ($, on) => {
  mock.clock(on)
  engine(on, UP)
  on('classic.PostToolUse', () => ({}))
  on('classic.Stop', () => ({}))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })

  await $.classic.PostToolUse(edit('/app/src/Navbar.tsx'))
  await $.tool.call({ tool: 'Bash', command: 'openbase b goto http://localhost:3000 && openbase b console --errors' })
  expect((await $.classic.Stop({ stop_hook_active: false })).block).toBeUndefined()

  await $.classic.PostToolUse(edit('/app/src/Navbar.tsx'))
  await $.tool.call({ tool: 'Bash', command: 'openbase b stop' })
  expect((await $.classic.Stop({ stop_hook_active: false })).block).toContain('/app/src/Navbar.tsx')
})

test('cliBrowserCheck reads shell commands', async () => {
  expect(cliBrowserCheck('Bash', { command: 'openbase b goto http://localhost:3000' })).toBe(true)
  expect(cliBrowserCheck('Bash', { command: 'cd app && openbase b --session qa snapshot -i' })).toBe(true)
  expect(cliBrowserCheck('PowerShell', { command: '& openbase.exe b screenshot shot.png' })).toBe(true)
  expect(cliBrowserCheck('Bash', { command: '/usr/local/bin/openbase b text' })).toBe(true)
  expect(cliBrowserCheck('Bash', { command: 'openbase b stop' })).toBe(false)
  expect(cliBrowserCheck('Bash', { command: 'echo openbase b goto' })).toBe(true)
  expect(cliBrowserCheck('Bash', { command: 'myopenbase b goto x' })).toBe(false)
  expect(cliBrowserCheck('Bash', { command: 'git commit -m "snapshot"' })).toBe(false)
  expect(cliBrowserCheck('Read', { command: 'openbase b goto x' })).toBe(false)
})

test('a screenshot result yields its image in either block shape', async () => {
  const mcp = [{ type: 'text', text: 'saved: x' }, { type: 'image', data: 'AAAA', mimeType: 'image/png' }]
  expect(resultImage(mcp)).toEqual({ data: 'AAAA', mimeType: 'image/png' })
  const api = [{ type: 'text', text: 'saved: x' }, { type: 'image', source: { type: 'base64', media_type: 'image/jpeg', data: '/9j/' } }]
  expect(resultImage(api)).toEqual({ data: '/9j/', mimeType: 'image/jpeg' })
  expect(resultImage([{ type: 'text', text: 'no picture' }])).toBe(undefined)
})

test('the shell\'s OPENBASE_URL and key win over the plugin options, as in .mcp.json', async () => {
  const opts = { server_url: 'https://opt.example', api_key: 'opt-key' }
  expect(cliEnv(opts, { OPENBASE_URL: 'https://shell.example', OPENBASE_API_KEY: 'shell-key' })).toEqual({})
  expect(cliEnv(opts, {})).toEqual({ OPENBASE_URL: 'https://opt.example', OPENBASE_API_KEY: 'opt-key' })
  expect(cliEnv(opts, { OPENBASE_URL: '', OPENBASE_API_KEY: ' ' })).toEqual({ OPENBASE_URL: 'https://opt.example', OPENBASE_API_KEY: 'opt-key' })
  expect(cliEnv({ server_url: '', api_key: '' }, {})).toEqual({})
})

test('with the shell set, the CLI runs on the shell\'s values', { options: { server_url: 'https://opt.example', api_key: 'opt-key' } }, async ($, on) => {
  mock.clock(on)
  const runs: { env?: Record<string, string> }[] = []
  engine(on, UP, { OPENBASE_URL: 'https://shell.example', OPENBASE_API_KEY: 'shell-key' }, runs)
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  await $.command.run({ command: 'openbase', args: 'status', origin: { kind: 'composer' }, presentation: { isFullscreen: false, columns: 120 } })
  expect(runs.length).toBeGreaterThan(0)
  for (const r of runs) {
    expect(r.env?.OPENBASE_URL).toBeUndefined()
    expect(r.env?.OPENBASE_API_KEY).toBeUndefined()
  }
})

test('with the shell unset, the CLI runs on the plugin options', { options: { server_url: 'https://opt.example', api_key: 'opt-key' } }, async ($, on) => {
  mock.clock(on)
  const runs: { env?: Record<string, string> }[] = []
  engine(on, UP, {}, runs)
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  await $.command.run({ command: 'openbase', args: 'status', origin: { kind: 'composer' }, presentation: { isFullscreen: false, columns: 120 } })
  expect(runs.at(-1)?.env).toEqual({ OPENBASE_URL: 'https://opt.example', OPENBASE_API_KEY: 'opt-key' })
})

test('link tokens never reach text a person sees', async () => {
  expect(redact('Get "http://h/v1/x/sessions/a/events/ws?after=0&token=SECRET": refused')).toBe('Get "http://h/v1/x/sessions/a/events/ws?after=0&token=…": refused')
  expect(redact('http://h/live/a/ws?live=SECRET')).toBe('http://h/live/a/ws?live=…')
})
