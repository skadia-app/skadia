import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { refreshToken } from '@/lib/auth'
import { resetAuthSession } from '@/lib/authSession'
import { RulePreview } from '../Preview'
import { makeRule } from './previewFixtures'

let account = 'user-1'
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useCurrentUserId: () => account,
}))
vi.mock('@/api/tags', () => ({ fetchTags: async () => [] }))
vi.mock('@/lib/auth', () => ({ getToken: () => null, refreshToken: vi.fn(async () => true) }))

const rule = makeRule()
const gear = makeRule({
  trigger_event: 'on_gear_usage_update',
  actions: [{ action: 'notify', params: { template: 'Check' } }],
  delivery_enabled: false,
})
const result = {
  matches: [],
  total_matches: 0,
  truncated: true,
  comparison: { added_count: 0, removed_count: 0, changed_count: 0, skipped_count: 0, truncated: false, items: [] },
}
const delivery = {
  target: 'gear',
  definition: gear,
  definition_digest: 'abc',
  matches: [],
  total_matches: 0,
  truncated: false,
}
const requests: { url: URL; init: RequestInit; resolve: (response: Response) => void }[] = []
const apply = () => screen.queryByRole('button', { name: 'Apply now' })
const enable = () => screen.queryByRole('button', { name: 'Enable delivery' })
const answer = (index: number, data: unknown = result) => requests[index].resolve(Response.json(data))

beforeEach(async () => {
  await i18n.changeLanguage('en')
  account = rule.user_id
  requests.length = 0
  vi.clearAllMocks()
  // Keep the response controllable even after abort to exercise late completions.
  vi.stubGlobal(
    'fetch',
    (path: string, init: RequestInit) =>
      new Promise<Response>(resolve => requests.push({ url: new URL(path, location.origin), init, resolve })),
  )
})

afterEach(() => {
  onlineManager.setOnline(true)
  vi.unstubAllGlobals()
})

function open(
  selected = rule.id,
  rules = [rule],
  client = new QueryClient({ defaultOptions: { queries: { staleTime: 300000 } } }),
) {
  const dialog = (selection: string, list: typeof rules) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <RulePreview selected={selection} rules={list} onClose={vi.fn()} onApplied={vi.fn()} />
      </MemoryRouter>
    </QueryClientProvider>
  )
  const view = render(dialog(selected, rules))
  return {
    client,
    close: view.unmount,
    change: (list: typeof rules, selection = selected) => view.rerender(dialog(selection, list)),
    invalidate: () => {
      void client.invalidateQueries({ queryKey: ['rule-preview'] })
    },
  }
}

it.each([rule.id, 'all', 'preview'])(
  'replaces %s even on immediate return to a fresh cached selection',
  async selected => {
    const view = open(selected)
    const first = requests[0]
    expect(first.init.method).toBe('POST')
    expect(first.init.body).toBeUndefined()
    expect(first.url.pathname).toBe('/api/v1/automation-rules' + (selected === rule.id ? '/rule-1' : '') + '/apply')
    expect(first.url.search).toBe('?dry_run=true&limit=50&offset=0&compare=true')
    answer(0)
    await screen.findByRole('button', { name: 'Next' })
    const from = screen.getByLabelText('From (UTC)')
    fireEvent.change(from, { target: { value: '2030-04-02' } })
    fireEvent.change(from, { target: { value: '' } })
    expect(requests).toHaveLength(3)
    expect(requests[1].init.signal?.aborted).toBe(true)
    expect(requests[2].url.href).toBe(first.url.href)
    expect(apply()).toBeNull()
    expect(screen.queryByRole('button', { name: 'Next' })).toBeNull()
    answer(2)
    await screen.findByRole('button', { name: 'Next' })
    await act(async () => requests[1].resolve(new Response(null, { status: 500 })))
    expect(screen.queryByRole('alert')).toBeNull()
    if (selected === 'preview') expect(apply()).toBeNull()
    else {
      fireEvent.click(apply()!)
      await waitFor(() => expect(requests).toHaveLength(4))
      expect(requests[3].url.search).toBe('')
      expect(requests[3].init.signal).toBeUndefined()
      view.close()
      answer(3, { job_id: 'job' })
    }
  },
)

it('aborts response reads, skips invalid dates and keeps other dialogs independent', async () => {
  const a = open()
  const reading = vi.fn(
    () =>
      new Promise((_, reject) =>
        requests[0].init.signal?.addEventListener('abort', () => reject(requests[0].init.signal?.reason)),
      ),
  )
  const response = Response.json(result)
  response.json = reading
  requests[0].resolve(response)
  await waitFor(() => expect(reading).toHaveBeenCalledOnce())
  fireEvent.change(screen.getByLabelText('From (UTC)'), { target: { value: '2030-01-02' } })
  expect(requests[0].init.signal?.aborted).toBe(true)
  fireEvent.change(screen.getByLabelText('To (UTC)'), { target: { value: '2030-01-01' } })
  expect(requests[1].init.signal?.aborted).toBe(true)
  expect(requests).toHaveLength(2)
  fireEvent.change(screen.getByLabelText('To (UTC)'), { target: { value: '' } })
  const b = open(rule.id, [rule], a.client)
  a.close()
  expect(requests[2].init.signal?.aborted).toBe(true)
  expect(requests[3].init.signal?.aborted).toBe(false)
  b.close()
  const c = open(rule.id, [rule], a.client)
  expect(requests[3].init.signal?.aborted).toBe(true)
  account = 'user-2'
  c.change([makeRule({ user_id: account })])
  expect(requests[4].init.signal?.aborted).toBe(true)
  expect(requests[5].init.signal?.aborted).toBe(false)
})

it('restarts on invalidation during both loads and rejects a click before the refresh renders', async () => {
  const view = open()
  view.invalidate()
  expect(requests[0].init.signal?.aborted).toBe(true)
  await act(async () => answer(0))
  expect(apply()).toBeNull()
  answer(1)
  const button = await screen.findByRole('button', { name: 'Apply now' })
  view.invalidate()
  fireEvent.click(button)
  view.invalidate()
  expect(requests[2].init.signal?.aborted).toBe(true)
  await act(async () => answer(2))
  await waitFor(() => expect(apply()).toBeNull())
  requests[3].resolve(new Response(null, { status: 500 }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Preview failed')
  expect(apply()).toBeNull()
  expect(requests).toHaveLength(4)
})

it('does not resume abandoned offline requests or reuse approval while paused', async () => {
  const view = open()
  answer(0)
  await screen.findByRole('button', { name: 'Apply now' })
  onlineManager.setOnline(false)
  view.invalidate()
  await waitFor(() => expect(apply()).toBeNull())
  view.change([gear])
  view.change([makeRule({ version: 4 })])
  await act(async () => onlineManager.setOnline(true))
  await waitFor(() => expect(requests).toHaveLength(2))
  expect(requests[1].url.searchParams.get('compare')).toBe('true')
  answer(1)
  await screen.findByRole('button', { name: 'Apply now' })
})

it.each([rule.id, 'all', 'preview'])(
  'resets %s on relevant revisions and drops a missing selection',
  async selected => {
    const view = open(selected)
    answer(0)
    fireEvent.click(await screen.findByRole('button', { name: 'Next' }))
    expect(requests[1].url.searchParams.get('offset')).toBe('50')
    view.change([makeRule({ times_applied: 5 }), makeRule({ ...gear, id: 'other' })])
    expect(requests).toHaveLength(2)
    view.change([makeRule({ version: 4 })])
    expect(requests[1].init.signal?.aborted).toBe(true)
    expect(requests[2].url.searchParams.get('offset')).toBe('0')
    view.change([])
    expect(requests[2].init.signal?.aborted).toBe(true)
    await act(async () => answer(2))
    expect(requests).toHaveLength(selected === rule.id ? 3 : 4)
    expect(apply()).toBeNull()
  },
)

it('rechecks delivery changes at the same version and keeps revocation available on failure', async () => {
  const view = open()
  view.change([gear])
  expect(requests[0].init.signal?.aborted).toBe(true)
  expect(requests[1].url.searchParams.has('compare')).toBe(false)
  answer(1, delivery)
  await screen.findByRole('button', { name: 'Enable delivery' })
  view.invalidate()
  await waitFor(() => expect(enable()).toBeNull())
  view.change([{ ...gear, delivery_enabled: true }])
  expect(requests[2].init.signal?.aborted).toBe(true)
  requests[3].resolve(new Response(null, { status: 500 }))
  await screen.findByRole('alert')
  expect(enable()).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Revoke delivery' }))
  await waitFor(() => expect(requests).toHaveLength(5))
  expect(requests[4].init).toMatchObject({ method: 'PUT', body: JSON.stringify({ enabled: false }) })
  expect(requests[4].init.signal).toBeUndefined()
  answer(4, { delivery_enabled: false })
})

it('keeps the approved digest and the existing PUT retry after a token refresh', async () => {
  const view = open(gear.id, [gear])
  answer(0, delivery)
  fireEvent.click(await screen.findByRole('button', { name: 'Enable delivery' }))
  await waitFor(() => expect(requests).toHaveLength(2))
  requests[1].resolve(new Response(null, { status: 401 }))
  await waitFor(() => expect(requests).toHaveLength(3))
  expect(refreshToken).toHaveBeenCalledOnce()
  for (const { init, url } of requests.slice(1)) {
    expect(url.pathname).toMatch(/\/gear-delivery$/)
    expect(init.method).toBe('PUT')
    expect(init.signal).toBeUndefined()
    expect(JSON.parse(String(init.body))).toEqual({ enabled: true, definition_digest: 'abc' })
  }
  view.close()
  answer(2, { delivery_enabled: true })
})

it('keeps the submitted application and filters when a refresh pauses before the write starts', async () => {
  const view = open()
  fireEvent.change(screen.getByLabelText('From (UTC)'), { target: { value: '2030-01-02' } })
  answer(1)
  const button = await screen.findByRole('button', { name: 'Apply now' })
  onlineManager.setOnline(false)
  fireEvent.click(button)
  view.invalidate()
  await waitFor(() => expect(apply()).toBeNull())
  await act(async () => onlineManager.setOnline(true))
  await waitFor(() => expect(requests.some(r => r.url.search === '?from=2030-01-02')).toBe(true))
  const writes = requests.filter(r => !r.url.searchParams.has('dry_run'))
  expect(writes).toHaveLength(1)
  expect(writes[0].url.pathname).toBe('/api/v1/automation-rules/rule-1/apply')
  expect(writes[0].init.method).toBe('POST')
  writes[0].resolve(Response.json({ job_id: 'job' }))
})

it('never changes queued approval into revocation when the list and preview disagree', async () => {
  const view = open(gear.id, [{ ...gear, delivery_enabled: true }])
  answer(0, delivery)
  const button = await screen.findByRole('button', { name: 'Enable delivery' })
  onlineManager.setOnline(false)
  fireEvent.click(button)
  view.invalidate()
  await waitFor(() => expect(enable()).toBeNull())
  await act(async () => onlineManager.setOnline(true))
  await waitFor(() => expect(requests.some(r => r.init.method === 'PUT')).toBe(true))
  const writes = requests.filter(r => r.init.method === 'PUT')
  expect(writes).toHaveLength(1)
  expect(JSON.parse(String(writes[0].init.body))).toEqual({ enabled: true, definition_digest: 'abc' })
  writes[0].resolve(Response.json({ delivery_enabled: true }))
})

it('keeps a confirmed revocation available while the preview is paused', async () => {
  const view = open(gear.id, [gear])
  answer(0, { ...delivery, definition: { ...gear, delivery_enabled: true } })
  await screen.findByRole('button', { name: 'Revoke delivery' })
  onlineManager.setOnline(false)
  view.invalidate()
  await screen.findByText('Checking...')
  const revoke = screen.getByRole('button', { name: 'Revoke delivery' })
  expect(revoke).toBeEnabled()
  fireEvent.click(revoke)
  await act(async () => onlineManager.setOnline(true))
  await waitFor(() => expect(requests.some(r => r.init.method === 'PUT')).toBe(true))
  const write = requests.find(r => r.init.method === 'PUT')!
  expect(JSON.parse(String(write.init.body))).toEqual({ enabled: false })
  write.resolve(Response.json({ delivery_enabled: false }))
})

it('does not resume a queued application after the session ends', async () => {
  const view = open('all')
  answer(0)
  const button = await screen.findByRole('button', { name: 'Apply now' })
  onlineManager.setOnline(false)
  fireEvent.click(button)
  await waitFor(() => expect(button).toBeDisabled())
  resetAuthSession()
  await act(async () => onlineManager.setOnline(true))
  await waitFor(() => expect(view.client.isMutating()).toBe(0))
  expect(requests).toHaveLength(1)
})

it('retains the last confirmed approval after a failed refresh and an offline retry', async () => {
  const view = open(gear.id, [gear])
  answer(0, { ...delivery, definition: { ...gear, delivery_enabled: true } })
  await screen.findByRole('button', { name: 'Revoke delivery' })
  view.invalidate()
  requests[1].resolve(new Response(null, { status: 500 }))
  await screen.findByRole('alert')
  onlineManager.setOnline(false)
  view.invalidate()
  await screen.findByText('Checking...')
  expect(screen.getByRole('button', { name: 'Revoke delivery' })).toBeEnabled()
  expect(enable()).toBeNull()
  view.close()
})
