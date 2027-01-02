import '@testing-library/jest-dom/vitest'
import { readFileSync } from 'node:fs'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Link, MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AgentOperation, AgentOperationDecision, AgentOperationPage } from '@/api/agentOperations'
import { ToastContainer } from '@/components/Toast'
import { ToastProvider } from '@/lib/toast'
import { ExternalAgentsSection } from './ExternalAgentsSection'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

// The answers are the examples the server is tested with. The files are not there when only the frontend is built, so
// they are no imports.
const example = <T,>(name: string): T =>
  JSON.parse(readFileSync(`../services/api/internal/handler/testdata/agent_operations/${name}.json`, 'utf8')) as T
const waiting = example<AgentOperationPage>('operations_pending')
const everything = example<AgentOperationPage>('operations_all')
const approveChanged = example<AgentOperationDecision>('approve_changed')
const approveExecuted = example<AgentOperationDecision>('approve_executed')
const approveRefused = example<Record<string, unknown>>('approve_refused')
const decline = example<AgentOperationDecision>('decline')
const nothing: AgentOperationPage = { operations: [], next_before: null, accesses: [] }
const listed = { read_scopes: [], write_scopes: [], version: '1', status: 'active', created_at: '2026-12-01T10:00:00Z' }
const SUMMARY = "Regel 'Evening rides' nachträglich anwenden"

describe('changes of connected programs', () => {
  let pending: AgentOperationPage
  let history: AgentOperationPage
  let inUse: { id: string; name: string }[]
  let decision: { status: number; body: unknown } | 'no answer'
  let calls: { method: string; path: string; body?: unknown }[]
  let user: ReturnType<typeof userEvent.setup>

  beforeEach(() => {
    pending = waiting
    history = everything
    inUse = []
    decision = { status: 200, body: approveExecuted }
    calls = []
    user = userEvent.setup()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).replace('/api/v1', '')
        const method = init?.method ?? 'GET'
        calls.push({ method, path, body: init?.body ? JSON.parse(init.body as string) : undefined })
        const json = (body: unknown, status = 200) =>
          new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
        if (method === 'POST') {
          if (decision === 'no answer') throw new TypeError('Failed to fetch')
          return json(decision.body, decision.status)
        }
        if (path === '/agent/rights-catalog') {
          const tool = { area: 'tags', requires_areas: ['tags'], available: true }
          return json({
            read_scopes: [],
            write_tools: [
              { ...tool, name: 'delete_tag', destructive: true },
              { ...tool, name: 'apply_automation_rule_retroactively', destructive: false },
            ],
          })
        }
        if (path === '/agent/accesses')
          return json({
            accesses: inUse.map(access => ({ ...listed, ...access })),
            max_accesses: 10,
            api_keys_enabled: true,
          })
        const query = new URLSearchParams(path.split('?')[1])
        if (query.get('status') === 'pending') return json(pending)
        const chosen = query.get('access_id')
        const before = Number(query.get('before') ?? Number.POSITIVE_INFINITY)
        const operations = history.operations.filter(o => (!chosen || o.access.id === chosen) && o.id < before)
        return json({ ...history, operations, next_before: query.has('before') ? null : history.next_before })
      }),
    )
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  function renderSection(address = '/settings?tab=ai') {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[address]}>
          <ToastProvider>
            <Link to="/settings?tab=ai#agent-changes">Zur Freigabe</Link>
            <ExternalAgentsSection />
            <ToastContainer />
          </ToastProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    return { client }
  }

  const region = () => document.getElementById('agent-changes') as HTMLElement
  const card = () => within(region()).findByRole('listitem', { name: SUMMARY })
  const press = async (name: string) => user.click(within(await card()).getByRole('button', { name }))
  const posts = () => calls.filter(call => call.method === 'POST')
  const ready = () =>
    waitFor(
      () => {
        for (const button of within(region()).getAllByRole('button', { name: 'Freigeben' }))
          expect(button).toBeEnabled()
      },
      { timeout: 3000 },
    )
  const settle = () => {
    pending = { ...waiting, operations: [] }
  }

  it('shows who wants what, how far it reaches and what stays', async () => {
    renderSection()
    const item = await card()
    expect(item).toHaveTextContent('Angefragt von „Example planner“')
    expect(item).toHaveTextContent(/Aktivitäten in der Auswahl\s*3/)
    expect(item).toHaveTextContent('nur die Aktivitäten, auf die sie passt')
    expect(item).toHaveTextContent(/nicht gesammelt rückgängig/)
    expect(item).toHaveTextContent(/verfällt die Anfrage am/)
    // Neither the deadline of the chat nor names out of the program code.
    expect(item).not.toHaveTextContent(/\d+s\b|apply_automation/)
  })

  it('approves exactly what is shown', async () => {
    renderSection()
    await card()
    settle()
    await press('Freigeben')
    expect(await screen.findByText(/Skadia wendet die Regel im Hintergrund an/)).toBeInTheDocument()
    expect(calls.find(call => call.method === 'POST')).toEqual({
      method: 'POST',
      path: '/agent/operations/42/approve',
      body: { preview_hash: 'a1b2' },
    })
    await waitFor(() => expect(region()).toHaveTextContent('Gerade wartet nichts auf deine Freigabe.'))
    expect(region()).toHaveFocus()
  })

  it('shows a new version and asks again when the content has changed', async () => {
    decision = { status: 200, body: approveChanged }
    renderSection()
    await card()
    pending = { ...waiting, operations: [approveChanged.operation] }
    await press('Freigeben')
    expect(await within(await card()).findByRole('alert')).toHaveTextContent(/Es wurde nichts ausgeführt/)
    expect(await card()).toHaveTextContent(/Aktivitäten in der Auswahl\s*4/)

    // A click that was on its way while the content changed decides nothing.
    await press('Freigeben')
    expect(posts()).toHaveLength(1)
    decision = { status: 200, body: approveExecuted }
    settle()
    await ready()
    await press('Freigeben')
    await waitFor(() => expect(calls.filter(call => call.method === 'POST')[1]?.body).toEqual({ preview_hash: 'c3d4' }))
  })

  it.each([
    [
      'Ablehnen',
      approveExecuted,
      'Diese Änderung wurde schon freigegeben. Skadia wendet die Regel im Hintergrund an, sobald der Auftrag an der Reihe ist.',
    ],
    ['Freigeben', decline, 'Diese Änderung wurde schon abgelehnt. Es wurde nichts geändert.'],
    [
      'Freigeben',
      { ...decline, operation: { ...decline.operation, state: 'ended' } },
      'Der Zugang wurde beendet. Es wurde nichts geändert.',
    ],
  ])('shows the outcome when another window was faster (%s)', async (action, body, text) => {
    decision = { status: 200, body }
    renderSection()
    await card()
    settle()
    await press(action)
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.queryByText('Abgelehnt. Es wurde nichts geändert.')).not.toBeInTheDocument()
  })

  it('declines', async () => {
    decision = { status: 200, body: decline }
    renderSection()
    await card()
    settle()
    await press('Ablehnen')
    expect(await screen.findByText('Abgelehnt. Es wurde nichts geändert.')).toBeInTheDocument()
    expect(calls.find(call => call.method === 'POST')?.path).toBe('/agent/operations/42/decline')
  })

  it.each([
    [approveRefused, /nicht lesen oder ändern darf: Ausrüstung/],
    [{ code: 'operation_unavailable' }, /kann die Änderung gerade nicht ausführen/],
    [{ code: 'operation_outdated' }, /wurde inzwischen bearbeitet/],
    [{ code: 'operation_invalid' }, /so nicht mehr möglich/],
    [{ code: 'operation_workshop_overtaken' }, /Einbauort oder der Status.*Lehne die Anfrage ab.*neu einreichen/],
    [{ code: 'operation_busy' }, /arbeitet gerade noch/],
  ])('says why a change cannot be made and lets the user decline it', async (body, text) => {
    decision = { status: 409, body }
    renderSection()
    await press('Freigeben')
    expect(await within(await card()).findByRole('alert')).toHaveTextContent(text)
    await waitFor(async () => expect(within(await card()).getByRole('button', { name: 'Ablehnen' })).toBeEnabled())
  })

  it.each(['no answer', { status: 409, body: { code: 'operation_unclear' } }] as const)(
    'does not claim an outcome it does not know (%o)',
    async answer => {
      decision = answer
      renderSection()
      await card()
      settle()
      await press('Freigeben')
      expect(await screen.findByText(/Es ist nicht sicher, ob deine Entscheidung angekommen ist/)).toBeInTheDocument()
    },
  )

  it('says for every stored rule that its trigger decides when it runs', async () => {
    const [first] = waiting.operations
    pending = { ...waiting, operations: [{ ...first, tool: 'create_automation_rule' }] }
    renderSection()
    expect(await within(region()).findByText(/^Wann die Regel arbeitet, bestimmt ihr Auslöser/)).toBeInTheDocument()
  })

  it('deletes only with a red button and without raw IDs', async () => {
    const operation: AgentOperation = {
      ...waiting.operations[0],
      tool: 'delete_tag',
      summary_params: { tag: 'Abend', direct_assignments: 12, zone: 'none', routes: 1, removals: 0, rules: 2 },
      preview: { tool: 'delete_tag', arguments: { tag_id: '55555555-5555-4555-8555-555555555555' } },
    }
    pending = { ...waiting, operations: [operation] }
    renderSection()
    const approve = await within(region()).findByRole('button', { name: 'Freigeben' })
    await waitFor(() => expect(approve).toHaveClass('bg-red-600'))
    // The heading names the change, the numbers stand below it.
    expect(within(region()).getByRole('heading', { name: 'Tag „Abend“ löschen (keine Zone).' })).toBeInTheDocument()
    expect(region()).toHaveTextContent('Direkte Aktivitätszuordnungen (12) · Routenverknüpfungen (1)')
    expect(region()).toHaveTextContent(/Das lässt sich nicht rückgängig machen/)
    expect(region()).not.toHaveTextContent('55555555')
  })

  it('stays out of the way until a program changed something', async () => {
    pending = nothing
    history = nothing
    renderSection()
    await screen.findByText(/Noch kein Zugang/)
    await waitFor(() => expect(calls.filter(call => call.path.startsWith('/agent/operations'))).toHaveLength(2))
    expect(region()).toBeEmptyDOMElement()
    expect(screen.queryByText('Verlauf')).not.toBeInTheDocument()

    // Whoever follows the link gets an answer.
    await user.click(screen.getByRole('link', { name: 'Zur Freigabe' }))
    expect(await within(region()).findByText('Gerade wartet nichts auf deine Freigabe.')).toBeInTheDocument()
    expect(region()).toHaveFocus()
  })

  it('lists the history with outcome and time, also of ended accesses', async () => {
    renderSection()
    const title = await screen.findByRole('heading', { name: 'Verlauf' })
    const list = within(title.closest('div.space-y-3') as HTMLElement)
    const entries = await list.findAllByRole('listitem')
    expect(entries.map(entry => entry.textContent)).toEqual([
      expect.stringContaining('Freigegeben, Auftrag angenommen'),
      expect.stringContaining('Sofort ausgeführt'),
      expect.stringContaining('Verfallen, nichts geändert'),
      expect.stringContaining('Zugang beendet, nichts geändert'),
    ])

    await user.selectOptions(list.getByRole('combobox', { name: 'Zugang' }), 'Example reader (beendet)')
    await waitFor(() => expect(list.getAllByRole('listitem')).toHaveLength(2))
    expect(calls.at(-1)?.path).toContain('access_id=22222222-2222-4222-8222-222222222222')
    await user.click(list.getByRole('button', { name: 'Ältere anzeigen' }))
    await waitFor(() => expect(calls.at(-1)?.path).toContain('before=39'))
  })

  it('tells accesses with the same name apart in the same way everywhere', async () => {
    const [planner, reader] = everything.accesses
    const accesses = [
      { ...planner, name: 'Laptop' },
      { ...reader, name: 'Laptop', ended: false },
    ]
    history = { ...everything, accesses }
    // It never sent a change, and the waiting list does not know the other ones.
    const silent = { id: '77777777-7777-4777-8777-777777777777', name: 'Laptop' }
    const single = { id: '88888888-8888-4888-8888-888888888888', name: 'Tablet' }
    inUse = [silent, single, { id: planner.id, name: 'Laptop' }]
    renderSection()
    const filter = await screen.findByRole('combobox', { name: 'Zugang' })
    expect(
      within(filter)
        .getAllByRole('option')
        .map(option => option.textContent),
    ).toEqual(['Alle Zugänge', `Laptop, ID ${planner.id.slice(0, 6)}`, `Laptop, ID ${reader.id.slice(0, 6)}`])
    const renamed = `Example planner (heißt jetzt Laptop, ID ${planner.id.slice(0, 6)})`
    expect(screen.getAllByText(renamed).length).toBeGreaterThan(0)
    expect(await card()).toHaveTextContent(`Angefragt von „${renamed}“`)
    expect(await screen.findByRole('heading', { name: 'Tablet' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Laptop, ID 777777' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Beenden: Laptop, ID 777777' }))
    expect(await screen.findByRole('dialog')).toHaveTextContent('Laptop, ID 777777')
    await user.keyboard('[Escape]')
    await user.click(screen.getByRole('button', { name: 'Bearbeiten: Laptop, ID 777777' }))
    expect(await screen.findByRole('dialog', { name: 'Zugang bearbeiten' })).toHaveTextContent('Laptop, ID 777777')
  })

  it('takes the latest name when another window renamed an access', async () => {
    const [planner] = everything.accesses
    inUse = [{ id: planner.id, name: 'Example planner' }]
    const { client } = renderSection()
    expect(await screen.findByRole('heading', { name: 'Example planner' })).toBeInTheDocument()
    history = { ...everything, accesses: [{ ...planner, name: 'New planner' }, everything.accesses[1]] }
    await new Promise(resolve => setTimeout(resolve, 5))
    await client.refetchQueries({ queryKey: ['agent-access', 'operations', 'all'] })
    expect(await screen.findByRole('heading', { name: 'New planner' })).toBeInTheDocument()
    expect(screen.getAllByText('Example planner (heißt jetzt New planner)').length).toBeGreaterThan(0)
  })

  const entries = (ids: number[]) =>
    ids.map(id => ({ ...waiting.operations[0], id, summary_params: { rule: `Rule ${id}` } }))

  it('leads to the first new entry after showing more', async () => {
    const regular = vi.mocked(fetch).getMockImplementation() as typeof fetch
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const older = String(input).includes('before=')
      if (!String(input).includes('/operations')) return regular(input, init)
      const operations = entries(older ? [40, 39] : [42, 41])
      return new Response(JSON.stringify({ ...waiting, operations, next_before: older ? null : 41 }), { status: 200 })
    })
    renderSection()
    for (const name of ['Weitere anzeigen', 'Ältere anzeigen']) {
      const more = await screen.findByRole('button', { name })
      const list = more.parentElement?.querySelector('ul') as HTMLElement
      more.focus()
      await user.keyboard('[Enter]')
      await waitFor(() => expect(list.children).toHaveLength(4))
      await waitFor(() => expect(list.children[2]).toHaveFocus())
      expect(more).not.toBeInTheDocument()
    }
  })

  it('stays in the list when nothing older is left', async () => {
    const regular = vi.mocked(fetch).getMockImplementation() as typeof fetch
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).includes('before=')
        ? new Response(JSON.stringify({ ...everything, operations: [], next_before: null }), { status: 200 })
        : regular(input, init),
    )
    renderSection()
    const more = await screen.findByRole('button', { name: 'Ältere anzeigen' })
    const list = more.parentElement?.querySelector('ul') as HTMLElement
    more.focus()
    await user.keyboard('[Enter]')
    await waitFor(() => expect(more).not.toBeInTheDocument())
    expect(list.lastElementChild).toHaveFocus()
  })

  it('keeps the focus at the button when showing more fails', async () => {
    const regular = vi.mocked(fetch).getMockImplementation() as typeof fetch
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).includes('before=') ? new Response('{}', { status: 500 }) : regular(input, init),
    )
    renderSection()
    const more = await screen.findByRole('button', { name: 'Ältere anzeigen' })
    more.focus()
    await user.keyboard('[Enter]')
    expect(await screen.findByText('Der Verlauf konnte nicht geladen werden.')).toBeInTheDocument()
    expect(more).toHaveFocus()
  })

  it('keeps the focus at a change whose buttons are out of reach for a moment', async () => {
    pending = { ...waiting, operations: entries([42, 41]) }
    const { client } = renderSection()
    const item = await within(region()).findByRole('listitem', { name: /Rule 41/ })
    within(item).getByRole('button', { name: 'Ablehnen' }).focus()
    pending = { ...waiting, operations: entries([41]) }
    await client.refetchQueries()
    await waitFor(() => expect(region().querySelectorAll('[data-change]')).toHaveLength(1))
    expect(item).toHaveFocus()
    await ready()
    await user.tab()
    expect(within(item).getByRole('button', { name: 'Freigeben' })).toHaveFocus()
  })

  it('says when only the choice of accesses is out of date', async () => {
    const { client } = renderSection()
    const filter = await screen.findByRole('combobox', { name: 'Zugang' })
    await user.selectOptions(filter, 'Example reader (beendet)')
    const text = 'Die Auswahl der Zugänge konnte nicht aktualisiert werden. Namen darin können veraltet sein.'
    expect(screen.queryByText(text)).not.toBeInTheDocument()
    const regular = vi.mocked(fetch).getMockImplementation() as typeof fetch
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).includes('status=all') && !String(input).includes('access_id=')
        ? new Response('{}', { status: 500 })
        : regular(input, init),
    )
    await client.refetchQueries()
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.queryByText('Der Verlauf konnte nicht geladen werden.')).not.toBeInTheDocument()
    vi.mocked(fetch).mockImplementation(regular)
    await user.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() => expect(screen.queryByText(text)).not.toBeInTheDocument())
  })

  it('offers a retry when the waiting changes cannot be loaded', async () => {
    const regular = vi.mocked(fetch).getMockImplementation() as typeof fetch
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).includes('/operations') ? new Response('{}', { status: 500 }) : regular(input, init),
    )
    renderSection()
    expect(await within(region()).findByRole('alert')).toHaveTextContent(/konnten nicht geladen werden/)
    vi.mocked(fetch).mockImplementation(regular)
    await user.click(within(region()).getByRole('button', { name: 'Erneut versuchen' }))
    expect(await card()).toBeInTheDocument()
  })

  const second = { ...waiting.operations[0], id: 41, summary_params: { rule: 'Morning rides' } }

  it('sends one decision for two clicks in the same moment', async () => {
    renderSection()
    const approve = within(await card()).getByRole('button', { name: 'Freigeben' })
    settle()
    act(() => {
      approve.click()
      approve.click()
    })
    await waitFor(() => expect(region()).toHaveTextContent('Gerade wartet nichts auf deine Freigabe.'))
    expect(posts()).toHaveLength(1)
  })

  it('does not let a double click decide about the next change as well', async () => {
    pending = { ...waiting, operations: [waiting.operations[0], second] }
    renderSection()
    await card()
    pending = { ...waiting, operations: [second] }
    await press('Freigeben')
    await waitFor(() => expect(within(region()).getAllByRole('button', { name: 'Freigeben' })).toHaveLength(1))
    const next = within(region()).getByRole('button', { name: 'Freigeben' })
    expect(next).toBeDisabled()
    await user.click(next)
    expect(posts()).toHaveLength(1)
    await ready()
  })

  it('takes a press back when the content changes under it', async () => {
    const { client } = renderSection()
    await card()
    const before = within(await card()).getByRole('button', { name: 'Freigeben' })
    before.focus()
    await user.keyboard('[Space>]')
    pending = { ...waiting, operations: [approveChanged.operation] }
    await client.refetchQueries()
    expect(await within(await card()).findByRole('alert')).toBeInTheDocument()
    expect(before).not.toBeInTheDocument()
    expect(await card()).toHaveFocus()
    await ready()
    await user.keyboard('[/Space]')
    expect(posts()).toHaveLength(0)

    // Back to the first version is a change too.
    pending = waiting
    await client.refetchQueries()
    await waitFor(async () => expect(await card()).toHaveTextContent(/Aktivitäten in der Auswahl\s*3/))
    expect(within(await card()).getByRole('alert')).toBeInTheDocument()
  })

  it('leaves the focus where the user went in the meantime', async () => {
    const { client } = renderSection()
    await card()
    screen.getByRole('link', { name: 'Zur Freigabe' }).focus()
    settle()
    await client.refetchQueries()
    await waitFor(() => expect(region()).toHaveTextContent('Gerade wartet nichts'))
    expect(screen.getByRole('link', { name: 'Zur Freigabe' })).toHaveFocus()
  })

  it('names the version that was decided, not the one shown here', async () => {
    const operation = { ...decline.operation, summary_params: { rule: 'Renamed rule' } }
    decision = { status: 200, body: { ...decline, operation } }
    renderSection()
    await card()
    settle()
    await press('Ablehnen')
    expect(await screen.findByText("Regel 'Renamed rule' nachträglich anwenden")).toBeInTheDocument()
  })

  it('removes a request only when the server says that it is gone', async () => {
    decision = { status: 404, body: {} }
    renderSection()
    await press('Freigeben')
    expect(await within(await card()).findByRole('alert')).toBeInTheDocument()

    decision = { status: 404, body: { code: 'operation_not_found' } }
    settle()
    await press('Ablehnen')
    expect(await screen.findByText('Diese Anfrage gibt es nicht mehr.')).toBeInTheDocument()
    await waitFor(() => expect(region()).toHaveTextContent('Gerade wartet nichts'))
  })

  it('reads tags and rules again after a change was made', async () => {
    const { client } = renderSection()
    client.setQueryData(['automation-rules'], [])
    await card()
    settle()
    await press('Freigeben')
    await waitFor(() => expect(client.getQueryState(['automation-rules'])?.isInvalidated).toBe(true))
  })

  it('shows a change like a deletion while it is not known to be harmless', async () => {
    const regular = vi.mocked(fetch).getMockImplementation() as typeof fetch
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).includes('/rights-catalog') ? new Response('{}', { status: 500 }) : regular(input, init),
    )
    renderSection()
    expect(within(await card()).getByRole('button', { name: 'Freigeben' })).toHaveClass('bg-red-600')
  })

  it('keeps a line break in a name out of the heading', async () => {
    const summary_params = {
      tag: 'Winter\nAbend',
      direct_assignments: 1,
      zone: 'none',
      routes: 0,
      removals: 0,
      rules: 0,
    }
    pending = { ...waiting, operations: [{ ...waiting.operations[0], tool: 'delete_tag', summary_params }] }
    renderSection()
    expect(
      await within(region()).findByRole('heading', { name: 'Tag „Winter Abend“ löschen (keine Zone).' }),
    ).toBeInTheDocument()
  })

  it('offers a retry when only the history cannot be loaded', async () => {
    const regular = vi.mocked(fetch).getMockImplementation() as typeof fetch
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).includes('status=all') ? new Response('{}', { status: 500 }) : regular(input, init),
    )
    renderSection()
    expect(await screen.findByText('Der Verlauf konnte nicht geladen werden.')).toBeInTheDocument()
    vi.mocked(fetch).mockImplementation(regular)
    await user.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('Freigegeben, Auftrag angenommen')).toBeInTheDocument()
  })
})
