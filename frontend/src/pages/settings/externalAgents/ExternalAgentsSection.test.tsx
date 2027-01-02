import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AgentRightsCatalog, ExternalAccess, ExternalAccessList } from '@/api/agentAccess'
import type { AgentOperationPage } from '@/api/agentOperations'
import { ToastContainer } from '@/components/Toast'
import { ToastProvider } from '@/lib/toast'
import { AGENT_RIGHTS_CATALOG_KEY } from '@/hooks/useAgentRightsCatalog'
import { ExternalAgentsSection } from './ExternalAgentsSection'

const KEY = `ska_${'k'.repeat(43)}`
const ADDRESS = `${window.location.origin}/api/v1/mcp`

const area = (id: string) => ({ id, kind: 'area' as const, default: true, available: true })

function testCatalog(): AgentRightsCatalog {
  return {
    read_scopes: [
      area('activities'),
      area('health'),
      area('documents'),
      { id: 'documents_text', kind: 'option', parent: 'documents', default: false, available: true },
      area('photos'),
      { id: 'sql', kind: 'right', default: true, available: true },
      // A scope this interface does not know yet.
      area('diary'),
    ],
    write_tools: [
      {
        name: 'rename_activity',
        area: 'activities',
        requires_areas: ['activities'],
        destructive: false,
        available: true,
      },
    ],
    external_write_areas: [
      {
        id: 'activities',
        tools: [
          { name: 'rename_activity', approval: 'never', requires_areas: ['activities'], available: true },
          { name: 'set_activity_gear', approval: 'never', requires_areas: ['activities', 'gear'], available: true },
        ],
      },
      {
        id: 'health',
        tools: [{ name: 'record_health_metric', approval: 'never', requires_areas: ['health'], available: true }],
      },
      {
        id: 'photos',
        tools: [{ name: 'delete_tag', approval: 'always', requires_areas: ['photos'], available: false }],
      },
    ],
  }
}

function access(overrides: Partial<ExternalAccess> = {}): ExternalAccess {
  return {
    id: 'a-1',
    name: 'Agent am Schreibtisch',
    read_scopes: ['activities', 'documents'],
    write_scopes: [],
    version: '1',
    status: 'active',
    key_prefix: 'ska_aaaaaaaa',
    created_at: '2026-12-01T10:00:00Z',
    key_created_at: '2026-12-01T10:00:00Z',
    expires_at: '2027-03-01T10:00:00Z',
    last_used_at: null,
    ...overrides,
  }
}

interface Call {
  method: string
  path: string
  body?: unknown
}

describe('ExternalAgentsSection', () => {
  let catalog: AgentRightsCatalog
  let list: ExternalAccessList
  let calls: Call[]
  let refusals: Record<string, { status: number; code?: string } | 'no answer'>
  let client: QueryClient
  let copied: string[]
  /** Holds back answers with the list while it is set. */
  let listDelay: Promise<void> | undefined
  let user: ReturnType<typeof userEvent.setup>

  function answer({ method, path, body }: Call): [number, unknown] {
    if (path === '/agent/rights-catalog') return [200, catalog]
    if (path.startsWith('/agent/operations')) {
      return [200, { operations: [], next_before: null, accesses: [] } satisfies AgentOperationPage]
    }
    if (method === 'GET') return [200, list]
    if (method === 'POST') {
      const id = path.split('/')[3]
      const issued = access(id ? list.accesses.find(item => item.id === id) : { id: 'a-new', ...(body as object) })
      const renewed = { ...issued, status: 'active' as const }
      list = { ...list, accesses: [renewed, ...list.accesses.filter(item => item.id !== renewed.id)] }
      return [201, { access: renewed, key: KEY }]
    }
    const id = path.split('/')[3]
    if (method === 'DELETE') {
      list = { ...list, accesses: list.accesses.filter(item => item.id !== id) }
      return [204, null]
    }
    list = { ...list, accesses: list.accesses.map(item => (item.id === id ? { ...item, ...(body as object) } : item)) }
    return [200, list.accesses.find(item => item.id === id)]
  }

  beforeEach(() => {
    catalog = testCatalog()
    list = { accesses: [], max_accesses: 10, api_keys_enabled: true }
    calls = []
    refusals = {}
    copied = []
    listDelay = undefined
    user = userEvent.setup()
    vi.spyOn(navigator.clipboard, 'writeText').mockImplementation(async text => {
      copied.push(text)
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const call: Call = {
          method: init?.method ?? 'GET',
          path: String(input).replace('/api/v1', ''),
          body: init?.body ? JSON.parse(init.body as string) : undefined,
        }
        calls.push(call)
        const refusal = refusals[`${call.method} ${call.path}`]
        if (refusal === 'no answer') throw new TypeError('Failed to fetch')
        if (refusal) {
          return new Response(JSON.stringify({ code: refusal.code }), {
            status: refusal.status,
            headers: { 'Content-Type': 'application/problem+json' },
          })
        }
        if (call.method === 'GET' && call.path === '/agent/accesses') await listDelay
        const [status, body] = answer(call)
        return new Response(status === 204 ? null : JSON.stringify(body), {
          status,
          headers: { 'Content-Type': 'application/json' },
        })
      }),
    )
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  function renderSection() {
    // Lists count as fresh for a while, as in the app.
    client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 5 * 60 * 1000 } } })
    return render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <ToastProvider>
            <ExternalAgentsSection />
            <ToastContainer />
          </ToastProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  }

  const button = (name: string) => screen.getByRole('button', { name })
  const writes = () => calls.filter(call => call.method !== 'GET')
  const cached = () =>
    JSON.stringify([
      client
        .getQueryCache()
        .getAll()
        .map(entry => entry.state),
      client
        .getMutationCache()
        .getAll()
        .map(entry => entry.state),
    ])

  async function openCreate() {
    await user.click(await screen.findByRole('button', { name: 'Zugang anlegen' }))
    const dialog = screen.getByRole('dialog', { name: 'Zugang anlegen' })
    await within(dialog).findByRole('switch', { name: 'Aktivitäten' })
    return dialog
  }

  it('creates an access with sensitive areas off and shows the key only once', async () => {
    renderSection()
    expect(await screen.findByText(/Noch kein Zugang/)).toBeInTheDocument()
    const dialog = await openCreate()

    const switches = within(dialog).getAllByRole('switch')
    expect(switches.filter(item => item.getAttribute('aria-checked') === 'true').map(item => item.ariaLabel)).toEqual([
      'Aktivitäten',
      'Dokumente',
      'Fotos',
    ])
    expect(within(dialog).getByRole('switch', { name: 'Freie Abfragen' })).toHaveAccessibleDescription(
      /nur die Bereiche, die du hier freigibst/,
    )
    // A new access only reads.
    expect(within(dialog).queryByRole('switch', { name: /Darf ändern/ })).not.toBeInTheDocument()
    expect(within(dialog).getByText(/Ein neuer Zugang liest nur/)).toBeInTheDocument()

    const submit = within(dialog).getByRole('button', { name: 'Zugang anlegen' })
    expect(submit).toBeDisabled()
    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), '  Agent am Laptop ')
    await user.click(within(dialog).getByRole('switch', { name: 'Fotos' }))
    await user.click(submit)

    const reveal = await screen.findByRole('dialog', { name: 'Zugang angelegt: Agent am Laptop' })
    expect(writes()).toEqual([
      {
        method: 'POST',
        path: '/agent/accesses',
        body: { name: 'Agent am Laptop', read_scopes: ['activities', 'documents'], expires_in_days: 90 },
      },
    ])
    for (const copy of within(reveal).getAllByRole('button', { name: 'Kopieren' })) await user.click(copy)
    expect(copied.slice(0, 2)).toEqual([KEY, ADDRESS])
    expect(JSON.parse(copied[2])).toEqual({
      mcpServers: { skadia: { type: 'http', url: ADDRESS, headers: { Authorization: `Bearer ${KEY}` } } },
    })

    expect(cached()).not.toContain(KEY)
    await user.keyboard('{Escape}')
    expect(reveal).toBeInTheDocument()
    await user.click(within(reveal).getByRole('checkbox'))
    await user.click(within(reveal).getByRole('button', { name: 'Schließen' }))

    expect(await screen.findByRole('heading', { name: 'Agent am Laptop' })).toBeInTheDocument()
    expect(document.body.innerHTML).not.toContain(KEY)
    expect(cached()).not.toContain(KEY)
    expect(JSON.stringify({ ...localStorage, ...sessionStorage })).not.toContain(KEY)
  })

  const tabTo = async (target: HTMLElement) => {
    for (let i = 0; i < 30 && document.activeElement !== target; i++) await user.tab()
    expect(target).toHaveFocus()
  }

  it('edits, renews and ends with the keyboard alone', async () => {
    list.accesses = [access()]
    renderSection()
    await tabTo(await screen.findByRole('button', { name: 'Bearbeiten: Agent am Schreibtisch' }))
    await user.keyboard('{Enter}')
    await tabTo(await screen.findByRole('switch', { name: 'Fotos' }))
    await user.keyboard(' ')
    await tabTo(button('Speichern'))
    await user.keyboard('{Enter}')
    expect(await screen.findByText('Liest: Aktivitäten, Dokumente, Fotos')).toBeInTheDocument()

    await tabTo(button('Neuer Schlüssel: Agent am Schreibtisch'))
    await user.keyboard('{Enter}')
    await tabTo(button('Schlüssel erstellen'))
    await user.keyboard('{Enter}')
    await screen.findByRole('dialog', { name: 'Neuer Schlüssel: Agent am Schreibtisch' })
    await tabTo(screen.getByRole('checkbox'))
    await user.keyboard(' {Tab}{Enter}')
    expect(button('Neuer Schlüssel: Agent am Schreibtisch')).toHaveFocus()

    await tabTo(button('Beenden: Agent am Schreibtisch'))
    await user.keyboard('{Enter}')
    await tabTo(button('Beenden'))
    await user.keyboard('{Enter}')
    expect(await screen.findByText(/Noch kein Zugang/)).toBeInTheDocument()
    expect(writes().map(call => call.method)).toEqual(['PUT', 'POST', 'DELETE'])
  })

  it('starts editing from the current areas, not from an older list', async () => {
    list.accesses = [access({ read_scopes: ['activities', 'health'] })]
    renderSection()
    await screen.findByText('Liest: Aktivitäten, Gesundheit')
    // Another device switches health off.
    list = { ...list, accesses: [access({ read_scopes: ['activities'] })] }
    await user.click(button('Bearbeiten: Agent am Schreibtisch'))
    await user.type(await screen.findByRole('textbox', { name: 'Name' }), ' 2')
    await user.click(button('Speichern'))
    await waitFor(() => expect(writes()).toHaveLength(1))
    expect(writes()[0].body).toEqual({
      name: 'Agent am Schreibtisch 2',
      read_scopes: ['activities'],
      write_scopes: [],
      version: '1',
    })
  })

  it('does not open an access that was ended elsewhere', async () => {
    list.accesses = [access()]
    renderSection()
    await screen.findByText('Liest: Aktivitäten, Dokumente')
    list = { ...list, accesses: [] }
    await user.click(button('Bearbeiten: Agent am Schreibtisch'))
    expect(await screen.findByText('Diesen Zugang gibt es nicht mehr.')).toBeInTheDocument()
    expect(await screen.findByText(/Noch kein Zugang/)).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(document.activeElement).toContainElement(button('Zugang anlegen'))
    expect(document.body).not.toHaveFocus()
  })

  it('does not replace a dialog that was opened while the current state was loading', async () => {
    list.accesses = [access()]
    renderSection()
    await screen.findByText('Liest: Aktivitäten, Dokumente')
    let release = () => {}
    listDelay = new Promise(resolve => {
      release = resolve
    })
    await user.click(button('Bearbeiten: Agent am Schreibtisch'))
    const dialog = await openCreate()
    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'Laptop')
    await act(async () => {
      release()
      await new Promise(resolve => setTimeout(resolve, 50))
    })
    expect(screen.queryByRole('dialog', { name: 'Zugang bearbeiten' })).not.toBeInTheDocument()
    expect(within(dialog).getByRole('textbox', { name: 'Name' })).toHaveValue('Laptop')
  })

  it('treats ending an access that is already gone as done', async () => {
    list.accesses = [access()]
    renderSection()
    await user.click(await screen.findByRole('button', { name: 'Beenden: Agent am Schreibtisch' }))
    refusals['DELETE /agent/accesses/a-1'] = { status: 404, code: 'access_not_found' }
    list = { ...list, accesses: [] }
    await user.click(button('Beenden'))
    expect(await screen.findByText(/Noch kein Zugang/)).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it.each(['no answer', { status: 502 }, { status: 504 }] as const)(
    'says what may have happened when the answer with the key is lost (%o)',
    async refusal => {
      list.accesses = [access()]
      refusals['POST /agent/accesses'] = refusal
      refusals['POST /agent/accesses/a-1/key'] = refusal
      renderSection()
      const dialog = await openCreate()
      await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'Laptop{Enter}')
      expect(await within(dialog).findByRole('alert')).toHaveTextContent(/sieh in der Liste nach/)
      await user.click(within(dialog).getByRole('button', { name: 'Abbrechen' }))
      await user.click(button('Neuer Schlüssel: Agent am Schreibtisch'))
      await user.click(button('Schlüssel erstellen'))
      expect(await screen.findByRole('alert')).toHaveTextContent(/gilt möglicherweise nicht mehr/)
    },
  )

  it('fails at once without a connection instead of locking the dialog', async () => {
    renderSection()
    const dialog = await openCreate()
    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'Laptop')
    onlineManager.setOnline(false)
    try {
      refusals['POST /agent/accesses'] = 'no answer'
      await user.click(within(dialog).getByRole('button', { name: 'Zugang anlegen' }))
      expect(await within(dialog).findByRole('alert')).toBeInTheDocument()
      await user.keyboard('{Escape}')
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    } finally {
      onlineManager.setOnline(true)
    }
  })

  it('keeps the focus in the section after the last allowed access was created', async () => {
    list = { ...list, max_accesses: 1 }
    renderSection()
    const dialog = await openCreate()
    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'Laptop{Enter}')
    await screen.findByRole('dialog', { name: 'Zugang angelegt: Laptop' })
    await screen.findByText(/1 von 1 Zugängen/)
    await user.click(screen.getByRole('checkbox'))
    await user.click(button('Schließen'))
    expect(document.activeElement).toContainElement(button('Zugang anlegen'))
    expect(document.body).not.toHaveFocus()
  })

  it('creates with the keyboard alone', async () => {
    renderSection()
    const create = await screen.findByRole('button', { name: 'Zugang anlegen' })
    await tabTo(create)
    await user.keyboard('{Enter}')
    expect(await screen.findByRole('switch', { name: 'Aktivitäten' })).toBeInTheDocument()
    await user.keyboard('Laptop{Enter}')
    await screen.findByRole('dialog', { name: 'Zugang angelegt: Laptop' })
    await tabTo(screen.getByRole('checkbox'))
    await user.keyboard(' {Tab}{Enter}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(create).toHaveFocus()
  })

  it('edits name and areas', async () => {
    list.accesses = [access()]
    renderSection()
    expect(await screen.findByText('Liest: Aktivitäten, Dokumente')).toBeInTheDocument()
    await user.click(button('Bearbeiten: Agent am Schreibtisch'))
    const dialog = await screen.findByRole('dialog', { name: 'Zugang bearbeiten' })
    expect(within(dialog).queryByRole('combobox')).not.toBeInTheDocument()
    await user.click(await within(dialog).findByRole('switch', { name: 'Gesundheit' }))
    await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText('Liest: Aktivitäten, Dokumente, Gesundheit')).toBeInTheDocument()
    expect(writes()).toEqual([
      {
        method: 'PUT',
        path: '/agent/accesses/a-1',
        body: {
          name: 'Agent am Schreibtisch',
          read_scopes: ['activities', 'documents', 'health'],
          write_scopes: [],
          version: '1',
        },
      },
    ])
  })

  it.each([
    ['expired', 'Abgelaufen', /Der Schlüssel ist abgelaufen/],
    ['revoked', 'Widerrufen', /Der Schlüssel wurde widerrufen/],
  ] as const)('offers a new key for an access whose key is %s', async (status, badge, hint) => {
    list.accesses = [access({ status })]
    renderSection()
    expect(await screen.findByText(badge)).toBeInTheDocument()
    expect(screen.getByText(hint)).toBeInTheDocument()
    expect(screen.queryByText(/Gültig bis/)).not.toBeInTheDocument()
    await user.click(button('Neuer Schlüssel: Agent am Schreibtisch'))
    await user.selectOptions(screen.getByRole('combobox', { name: 'Gültigkeit' }), 'never')
    await user.click(button('Schlüssel erstellen'))
    await screen.findByRole('dialog', { name: 'Neuer Schlüssel: Agent am Schreibtisch' })
    expect(writes()).toEqual([{ method: 'POST', path: '/agent/accesses/a-1/key', body: { expires_in_days: null } }])
    expect(cached()).not.toContain(KEY)
  })

  it('offers a new key for an access without one', async () => {
    list.accesses = [access({ status: 'revoked', key_prefix: '', key_created_at: null, expires_at: null })]
    renderSection()
    expect(await screen.findByText('Widerrufen')).toBeInTheDocument()
    expect(screen.queryByText('Ohne Ablauf')).not.toBeInTheDocument()
    expect(button('Neuer Schlüssel: Agent am Schreibtisch')).toBeEnabled()
  })

  it('ends an access after confirmation and keeps the focus in the section', async () => {
    list.accesses = [access()]
    renderSection()
    await user.click(await screen.findByRole('button', { name: 'Beenden: Agent am Schreibtisch' }))
    await user.click(button('Beenden'))
    expect(await screen.findByText(/Noch kein Zugang/)).toBeInTheDocument()
    expect(writes()).toEqual([{ method: 'DELETE', path: '/agent/accesses/a-1', body: undefined }])
    expect(document.activeElement).toContainElement(button('Zugang anlegen'))
    expect(document.body).not.toHaveFocus()
  })

  it('keeps accesses editable and endable while keys are switched off', async () => {
    list = { ...list, accesses: [access()], api_keys_enabled: false }
    renderSection()
    expect(await screen.findByRole('status')).toHaveTextContent(/in dieser Installation abgeschaltet/)
    expect(button('Zugang anlegen')).toBeDisabled()
    expect(button('Neuer Schlüssel: Agent am Schreibtisch')).toBeDisabled()
    expect(button('Bearbeiten: Agent am Schreibtisch')).toBeEnabled()
    expect(button('Beenden: Agent am Schreibtisch')).toBeEnabled()
  })

  it('explains the limit', async () => {
    list = { ...list, accesses: [access()], max_accesses: 1 }
    renderSection()
    expect(await screen.findByText(/1 von 1 Zugängen. Beende einen/)).toBeInTheDocument()
    expect(button('Zugang anlegen')).toBeDisabled()
  })

  it('hides areas the installation lacks and names granted ones as not available', async () => {
    catalog.read_scopes[3].available = false
    list.accesses = [access({ read_scopes: ['documents', 'documents_text'] })]
    renderSection()
    expect(await screen.findByText('Liest: Dokumente, Dokumenttext (nicht verfügbar)')).toBeInTheDocument()
    await user.click(button('Bearbeiten: Agent am Schreibtisch'))
    await screen.findByRole('switch', { name: 'Dokumente' })
    expect(screen.queryByRole('switch', { name: 'Dokumenttext' })).not.toBeInTheDocument()
    await user.click(button('Speichern'))
    await waitFor(() => expect(writes()).toHaveLength(1))
    expect(writes()[0].body).toMatchObject({ read_scopes: ['documents', 'documents_text'] })
  })

  it('drops an area that becomes unavailable while the form is open', async () => {
    refusals['POST /agent/accesses'] = { status: 503, code: 'feature_unavailable' }
    renderSection()
    const dialog = await openCreate()
    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'Laptop')
    await user.click(within(dialog).getByRole('switch', { name: 'Dokumenttext' }))
    catalog = testCatalog()
    catalog.read_scopes[3].available = false
    await user.click(within(dialog).getByRole('button', { name: 'Zugang anlegen' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/gerade nicht verfügbar/)
    await waitFor(() => expect(within(dialog).queryByRole('switch', { name: 'Dokumenttext' })).not.toBeInTheDocument())

    refusals = {}
    await user.click(within(dialog).getByRole('button', { name: 'Zugang anlegen' }))
    await screen.findByRole('dialog', { name: 'Zugang angelegt: Laptop' })
    expect(writes()[1].body).toMatchObject({ read_scopes: ['activities', 'documents', 'photos'] })
  })

  it.each([
    [409, 'max_accesses_reached', /Höchstzahl an Zugängen/],
    [403, 'api_keys_disabled', /abgeschaltet/],
    [400, 'invalid_name', /höchstens 100 Zeichen/],
    [429, undefined, /Zu viele Versuche/],
    [401, undefined, /Deine Sitzung ist beendet/],
    [500, undefined, /Das hat nicht geklappt/],
  ])('keeps the form open and explains a refusal (%s %s)', async (status, code, text) => {
    refusals['POST /agent/accesses'] = { status, code }
    renderSection()
    const dialog = await openCreate()
    const name = within(dialog).getByRole('textbox', { name: 'Name' })
    await user.type(name, 'Laptop')
    await user.click(within(dialog).getByRole('button', { name: 'Zugang anlegen' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(text)
    expect(name).toHaveValue('Laptop')
  })

  it('offers a retry when the list cannot be loaded', async () => {
    refusals['GET /agent/accesses'] = { status: 500 }
    renderSection()
    expect(await screen.findByRole('alert')).toHaveTextContent('Zugänge konnten nicht geladen werden.')
    refusals = {}
    await user.click(button('Erneut versuchen'))
    expect(await screen.findByText(/Noch kein Zugang/)).toBeInTheDocument()
  })

  describe('what a program may change', () => {
    async function openEdit() {
      renderSection()
      await user.click(await screen.findByRole('button', { name: 'Bearbeiten: Agent am Schreibtisch' }))
      const dialog = await screen.findByRole('dialog', { name: 'Zugang bearbeiten' })
      await within(dialog).findByRole('switch', { name: 'Aktivitäten' })
      return dialog
    }

    it('allows changes per area and says which of them wait for the user', async () => {
      list.accesses = [access()]
      const dialog = await openEdit()
      expect(screen.getByText('Darf nichts ändern')).toBeInTheDocument()
      // Only areas in which something can be changed here have the switch.
      expect(within(dialog).getAllByRole('switch', { name: /Darf ändern/ })).toHaveLength(2)
      const write = within(dialog).getByRole('switch', { name: 'Aktivitäten: Darf ändern' })
      expect(write).toHaveAccessibleDescription(
        /Sofort, ohne Nachfrage: Aktivität umbenennen und Gear .* \(braucht Lesezugriff auf: Ausrüstung\)/,
      )
      expect(within(dialog).getByRole('switch', { name: 'Gesundheit: Darf ändern' })).toBeDisabled()
      await user.click(write)
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
      expect(await screen.findByText('Darf ändern: Aktivitäten')).toBeInTheDocument()
      expect(writes()[0].body).toMatchObject({ write_scopes: ['activities'], version: '1' })
    })

    it('says in the list when nothing can be changed in an area at present', async () => {
      list.accesses = [access({ write_scopes: ['activities', 'photos'] })]
      renderSection()
      expect(await screen.findByText('Darf ändern: Aktivitäten, Fotos (nicht verfügbar)')).toBeInTheDocument()
    })

    it('takes changing away with reading and does not bring it back', async () => {
      list.accesses = [access({ write_scopes: ['activities'] })]
      const dialog = await openEdit()
      const read = within(dialog).getByRole('switch', { name: 'Aktivitäten' })
      const write = within(dialog).getByRole('switch', { name: 'Aktivitäten: Darf ändern' })
      expect(write).toBeChecked()
      await user.click(read)
      expect(write).not.toBeChecked()
      expect(write).toBeDisabled()
      await user.click(read)
      expect(write).toBeEnabled()
      expect(write).not.toBeChecked()
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(writes()).toHaveLength(1))
      expect(writes()[0].body).toMatchObject({ read_scopes: ['documents', 'activities'], write_scopes: [] })
    })

    it('starts again from the stored state when another window was faster', async () => {
      list.accesses = [access({ write_scopes: ['activities'] })]
      const dialog = await openEdit()
      await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), ' 2')
      // The other window takes the right away.
      list = { ...list, accesses: [access({ write_scopes: [], version: '2' })] }
      refusals['PUT /agent/accesses/a-1'] = { status: 409, code: 'access_changed' }
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))

      const again = await screen.findByRole('dialog', { name: 'Zugang bearbeiten' })
      expect(await within(again).findByRole('alert')).toHaveTextContent(/Es wurde nichts gespeichert/)
      expect(within(again).getByRole('switch', { name: 'Aktivitäten: Darf ändern' })).not.toBeChecked()
      expect(within(again).getByRole('textbox', { name: 'Name' })).toHaveValue('Agent am Schreibtisch')
      expect(screen.queryByText('Zugang gespeichert')).not.toBeInTheDocument()

      refusals = {}
      await user.click(within(again).getByRole('button', { name: 'Speichern' }))
      await screen.findByText('Zugang gespeichert')
      expect(writes()[1].body).toMatchObject({ write_scopes: [], version: '2' })
    })

    it.each([
      ['granting', [], true],
      ['withdrawing', ['activities'], true],
      ['only renaming', ['activities'], false],
    ])('does not take %s as stored when an older instance answers', async (_, before, toggles) => {
      list.accesses = [access({ write_scopes: before })]
      const dialog = await openEdit()
      if (toggles) await user.click(within(dialog).getByRole('switch', { name: 'Aktivitäten: Darf ändern' }))
      else await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), ' 2')
      const old = access()
      delete old.write_scopes
      delete old.version
      const regular = vi.mocked(fetch).getMockImplementation()
      vi.mocked(fetch).mockImplementation(async (input, init) =>
        init?.method === 'PUT'
          ? new Response(JSON.stringify(old), { headers: { 'Content-Type': 'application/json' } })
          : (regular as typeof fetch)(input, init),
      )
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
      const notice = toggles ? 'Änderungsrechte nicht bestätigt' : 'Zugang gespeichert'
      expect(await screen.findByText(notice)).toBeInTheDocument()
      if (toggles) expect(screen.queryByText('Zugang gespeichert')).not.toBeInTheDocument()
    })

    it('offers no switches while an older instance answers', async () => {
      const old = access()
      delete old.write_scopes
      delete old.version
      list.accesses = [old]
      const dialog = await openEdit()
      expect(within(dialog).queryByRole('switch', { name: /Darf ändern/ })).not.toBeInTheDocument()
      expect(within(dialog).getByText(/lässt sich gerade nicht einstellen/)).toBeInTheDocument()
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(writes()).toHaveLength(1))
      expect(writes()[0].body).toEqual({ name: 'Agent am Schreibtisch', read_scopes: ['activities', 'documents'] })
    })

    it('does not add a right that the form no longer offers', async () => {
      list.accesses = [access()]
      const dialog = await openEdit()
      const write = () => within(dialog).queryByRole('switch', { name: 'Aktivitäten: Darf ändern' })
      await user.click(write() as HTMLElement)
      // Meanwhile the installation loses the function.
      for (const tool of catalog.external_write_areas?.[0].tools ?? []) tool.available = false
      await client.refetchQueries({ queryKey: AGENT_RIGHTS_CATALOG_KEY })
      await waitFor(() => expect(write()).not.toBeInTheDocument())
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(writes()).toHaveLength(1))
      expect(writes()[0].body).toMatchObject({ write_scopes: [] })
    })

    it('lets the user take a right away while nothing can be changed in the area', async () => {
      list.accesses = [access({ read_scopes: ['activities', 'photos'], write_scopes: ['photos'] })]
      const dialog = await openEdit()
      const write = within(dialog).getByRole('switch', { name: 'Fotos: Darf ändern' })
      expect(write).toHaveAccessibleDescription(/Gerade lässt sich hier nichts ändern/)
      await user.click(write)
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(writes()).toHaveLength(1))
      expect(writes()[0].body).toMatchObject({ write_scopes: [] })
    })

    it('still takes a right away when an older instance answers in between', async () => {
      list.accesses = [access({ write_scopes: ['activities'] })]
      const dialog = await openEdit()
      await user.click(within(dialog).getByRole('switch', { name: 'Aktivitäten: Darf ändern' }))
      delete catalog.external_write_areas
      await client.refetchQueries({ queryKey: AGENT_RIGHTS_CATALOG_KEY })
      expect(await within(dialog).findByText(/lässt sich gerade nicht einstellen/)).toBeInTheDocument()
      await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(writes()).toHaveLength(1))
      expect(writes()[0].body).toMatchObject({ write_scopes: [], version: '1' })
    })
  })
})
