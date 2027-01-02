import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, renderHook, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { row, workshopResponse, type HomeAccount } from '@/test/workshopHomeFixtures'
import { createGear, downloadGearDocument } from '@/api/gear'
import { ApiError } from '@/api/client'
import type { GearMergePanelProps } from '@/components/GearMergePanel'
import { useCatalogDrafts } from '@/components/gear/workshop/catalog/drafts'
import GearPage from './GearPage'

// Synthetic accounts: the workshop endpoint answers per signed-in user.
const server = vi.hoisted(() => ({
  user: 'owner-a',
  accounts: {} as Record<string, HomeAccount>,
  requests: [] as { user: string; path: string; body?: unknown }[],
  // Workshop reads that fail with a server error before answering again.
  failures: 0,
  // Merges the panel was told about.
  merged: 0,
  // Pairs of equipment that may be the same, and the equipment they name.
  duplicates: [] as [string, string][],
  gear: [] as { id: string; name: string }[],
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn((path: string, init?: { body?: { decisions?: Record<string, string> } }) => {
    server.requests.push({ user: server.user, path, body: init?.body })
    if (path === '/gear/workshop/preview') {
      const answered = !!init?.body?.decisions
      return Promise.resolve({
        revision: 'r1',
        digest: answered ? 'answered' : 'asked',
        operations: [],
        impact: null,
        issues: answered
          ? null
          : [
              {
                key: 'merge:dup-bike:opening:distance_m',
                code: 'mergeOpening',
                severity: 'blocking',
                target: { kind: 'gear', id: 'dup-bike' },
                parameters: { metric: 'distance_m', source: { value: 5000 }, primary: { value: 9000 } },
                choices: ['source', 'primary'],
              },
            ],
      })
    }
    if (path === '/gear/workshop/commit')
      return Promise.resolve({ requestId: 'x', revision: 'r2', operationIds: ['m1'] })
    if (!path.startsWith('/gear/workshop')) return Promise.reject(new Error(`unexpected request ${path}`))
    if (server.failures > 0) {
      server.failures--
      return Promise.reject(new ApiError(503, 'unavailable'))
    }
    return Promise.resolve(workshopResponse(server.accounts[server.user], path))
  }),
}))
vi.mock('@/api/gear', () => ({
  fetchGear: vi.fn(() => Promise.resolve(server.gear)),
  createGear: vi.fn(),
  fetchGearDocuments: vi.fn(() => Promise.resolve([])),
  downloadGearDocumentBlob: vi.fn(),
  downloadGearDocument: vi.fn(),
}))
vi.mock('@/api/gearMerge', () => ({ getGearDuplicateCandidates: vi.fn(() => Promise.resolve(server.duplicates)) }))
vi.mock('@/api/hardware', () => ({ fetchDevices: vi.fn(() => Promise.resolve([])) }))
vi.mock('@/components/MaintenanceAlerts', () => ({ default: () => <p>legacy alerts</p> }))
vi.mock('@/components/GearMergePanel', () => ({
  default: ({ workshop }: GearMergePanelProps) => (
    <button
      type="button"
      onClick={() =>
        workshop?.merge({ kind: 'gear', id: 'dup-bike' }, { kind: 'gear', id: 'a-bike' }, () => server.merged++)
      }
    >
      keep Alpha bike
    </button>
  ),
}))
// Tab bodies have their own tests; here they report the props the page gives them.
const bodies = vi.hoisted(() => ({ props: {} as Record<string, Record<string, unknown>> }))
function body(name: string) {
  return (props: Record<string, unknown>) => {
    bodies.props[name] = props
    return <p>{name} body</p>
  }
}
vi.mock('@/components/gear/workshop/Parts', () => ({ Parts: body('parts') }))
vi.mock('@/components/gear/workshop/account/AccountMaintenance', () => ({ AccountMaintenance: body('maintenance') }))
vi.mock('@/components/gear/workshop/account/AccountAnalysis', () => ({ AccountAnalysis: body('analysis') }))
vi.mock('@/components/gear/workshop/catalog/CatalogManager', () => ({ CatalogManager: body('templates') }))
vi.mock('@/components/gear/workshop/review/ReviewCenter', () => ({ ReviewCenter: body('review') }))
vi.mock('@/components/gear/workshop/history/HistoryPanel', () => ({ HistoryPanel: body('history') }))
vi.mock('@/providers/UserProvider', () => ({
  useAccountCurrency: () => 'EUR',
  useCurrentUserId: () => server.user,
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

function Probe() {
  const location = useLocation()
  return <output data-testid="location">{location.pathname + location.search}</output>
}

function renderPage(path = '/gear') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
  const tree = () => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <GearPage />
        <Probe />
      </MemoryRouter>
    </QueryClientProvider>
  )
  const result = render(tree())
  return { ...result, client, rerenderPage: () => result.rerender(tree()) }
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  server.user = 'owner-a'
  server.requests = []
  server.failures = 0
  server.merged = 0
  server.duplicates = []
  server.gear = []
  server.accounts = {
    'owner-a': {
      activated: true,
      rows: [row('gear', 'a-bike', 'Alpha bike')],
      notices: [],
      operations: [],
    },
    'owner-b': {
      activated: true,
      rows: [row('gear', 'b-bike', 'Beta bike')],
      notices: [],
      operations: [],
    },
    legacy: { activated: false, rows: [], notices: [], operations: [] },
  }
})

describe('GearPage while the account moves to the workshop', () => {
  async function move(client: QueryClient) {
    server.accounts.legacy.activated = true
    await client.invalidateQueries({ queryKey: ['workshop'] })
  }

  it('keeps an open form, continues with its entries in the workshop and saves nothing by itself', async () => {
    const user = userEvent.setup()
    server.user = 'legacy'
    const { client } = renderPage('/gear?type=bike')
    await user.click(await screen.findByRole('button', { name: 'Add gear' }))
    await user.type(screen.getByLabelText(/^Name/), 'Winter bike')
    await user.type(screen.getByLabelText('Brand'), 'Example')
    await move(client)
    expect(await screen.findByText('Your equipment is now kept in the workshop')).toBeInTheDocument()
    expect(screen.getByLabelText(/^Name/)).toHaveValue('Winter bike')
    await user.click(screen.getByRole('button', { name: 'Take entries along' }))
    const editor = await screen.findByRole('dialog')
    expect(within(editor).getByLabelText(/^Name/)).toHaveValue('Winter bike')
    expect(within(editor).getByLabelText('Brand')).toHaveValue('Example')
    expect(createGear).not.toHaveBeenCalled()
    expect(server.requests.some(request => /preview|commit/.test(request.path))).toBe(false)
  })

  it('switches by itself once a postponed form is closed, and at once without a form', async () => {
    const user = userEvent.setup()
    server.user = 'legacy'
    const { client } = renderPage('/gear?type=bike')
    await user.click(await screen.findByRole('button', { name: 'Add gear' }))
    await user.type(screen.getByLabelText(/^Name/), 'Winter bike')
    await move(client)
    await user.click(await screen.findByRole('button', { name: 'Later' }))
    expect(screen.queryByText('Your equipment is now kept in the workshop')).not.toBeInTheDocument()
    expect(screen.getByLabelText(/^Name/)).toHaveValue('Winter bike')
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByText('legacy alerts')).not.toBeInTheDocument())
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    cleanup()
    server.accounts.legacy.activated = false
    const idle = renderPage('/gear?type=bike')
    expect(await screen.findByText('legacy alerts')).toBeInTheDocument()
    await move(idle.client)
    await waitFor(() => expect(screen.queryByText('legacy alerts')).not.toBeInTheDocument())
  })
})

describe('GearPage in the workshop', () => {
  it('shows the workshop home with equipment once the account is taken over', async () => {
    renderPage()
    expect(await screen.findByRole('heading', { name: 'Gear', level: 1 })).toBeInTheDocument()
    expect(await screen.findByText('Alpha bike')).toBeInTheDocument()
    expect(screen.queryByText('legacy alerts')).not.toBeInTheDocument()
    expect(screen.queryByTestId('workshop-thumbnail')).not.toBeInTheDocument()
  })

  it('shows the photo of equipment that has one', async () => {
    server.accounts['owner-a'].rows = [
      row('gear', 'a-bike', 'Alpha bike', { photoDocumentId: 'photo-a' }),
      row('gear', 'a-skis', 'Alpha skis'),
    ]
    renderPage()
    await screen.findByText('Alpha skis')
    expect(screen.getAllByTestId('workshop-thumbnail')).toHaveLength(1)
    await waitFor(() => expect(downloadGearDocument).toHaveBeenCalledExactlyOnceWith('photo-a', 'card'))
  })

  it('keeps the original page while the account is not taken over', async () => {
    server.user = 'legacy'
    renderPage()
    expect(await screen.findByText('legacy alerts')).toBeInTheDocument()
    expect(screen.queryByRole('tablist', { name: 'Equipment sections' })).not.toBeInTheDocument()
  })

  it('explains on the original page why the switch to the workshop history waits', async () => {
    server.user = 'legacy'
    server.accounts.legacy.takeover = { state: 'unbalanced', reason: 'balance_loss' }
    renderPage()
    const title = await screen.findByText('The switch to the workshop history is waiting')
    const notice = title.closest('div[role="status"]') as HTMLElement
    expect(notice).toHaveTextContent('cannot be fully derived from your activities')
    expect(screen.getByText('legacy alerts')).toBeInTheDocument()
  })

  it('shows no notice while the switch is only being checked', async () => {
    server.user = 'legacy'
    server.accounts.legacy.takeover = { state: 'checking' }
    renderPage()
    expect(await screen.findByText('legacy alerts')).toBeInTheDocument()
    expect(screen.queryByText('The switch to the workshop history is waiting')).not.toBeInTheDocument()
  })

  it('says when the workshop cannot be read and loads it again on request', async () => {
    const user = userEvent.setup()
    // The first read and both retries fail.
    server.failures = 3
    renderPage()
    const notice = await screen.findByRole('alert')
    expect(notice).toHaveTextContent('The workshop cannot be loaded right now.')
    expect(screen.getByText('legacy alerts')).toBeInTheDocument()
    await user.click(within(notice).getByRole('button', { name: 'Try again' }))
    expect(await screen.findByText('Alpha bike')).toBeInTheDocument()
    expect(screen.queryByText('legacy alerts')).not.toBeInTheDocument()
  })

  it('offers the workshop when the original page writes to a taken-over account', async () => {
    const user = userEvent.setup()
    server.user = 'legacy'
    const { client } = renderPage()
    await screen.findByText('legacy alerts')
    // The account was taken over meanwhile, e.g. in another tab.
    server.accounts.legacy.activated = true
    const problem = { status: 409, code: 'workshop_preview_required' }
    await client
      .getMutationCache()
      .build(client, { mutationFn: () => Promise.reject(new ApiError(409, JSON.stringify(problem), problem)) })
      .execute(undefined)
      .catch(() => undefined)
    const notice = await screen.findByRole('alert')
    await user.click(within(notice).getByRole('button', { name: 'Open in the workshop' }))
    expect(await screen.findByRole('tablist', { name: 'Equipment sections' })).toBeInTheDocument()
  })

  it('never shows the previous account after an account switch', async () => {
    const page = renderPage('/gear?status=all')
    await screen.findByText('Alpha bike')
    server.user = 'owner-b'
    page.rerenderPage()
    expect(await screen.findByText('Beta bike')).toBeInTheDocument()
    expect(screen.queryByText('Alpha bike')).not.toBeInTheDocument()
    // Every view of the second account was requested while it was signed in.
    expect(server.requests.some(r => r.user === 'owner-b' && r.path.includes('kind=gear'))).toBe(true)

    server.user = 'legacy'
    page.rerenderPage()
    expect(await screen.findByText('legacy alerts')).toBeInTheDocument()
    expect(screen.queryByText('Beta bike')).not.toBeInTheDocument()
  })

  it('opens the equipment editor for new equipment', async () => {
    renderPage('/gear?type=winter')
    const add = await screen.findByRole('button', { name: 'Add gear' })
    fireEvent.click(add)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    expect(within(screen.getByRole('dialog')).getAllByRole('button').length).toBeGreaterThan(0)
  })

  async function press(target: HTMLElement) {
    const user = userEvent.setup()
    await user.click(target)
  }
  const address = () => screen.getByTestId('location')

  it('bundles overview, parts, maintenance and history and keeps the category filter', async () => {
    renderPage('/gear?type=winter')
    const tabs = await screen.findByRole('tablist', { name: 'Equipment sections' })
    expect(
      within(tabs)
        .getAllByRole('tab')
        .map(tab => tab.textContent),
    ).toEqual(['Overview', 'Parts', 'Maintenance', 'History'])
    for (const [name, marker, search] of [
      ['Parts', 'parts body', '?type=winter&tab=inventory'],
      ['Maintenance', 'maintenance body', '?type=winter&tab=maintenance'],
      ['History', 'history body', '?type=winter&tab=history'],
      ['Overview', 'Open maintenance', '?type=winter'],
    ]) {
      await press(within(tabs).getByRole('tab', { name }))
      expect(await screen.findByText(marker)).toBeInTheDocument()
      expect(address()).toHaveTextContent(`/gear${search}`)
    }
    expect(bodies.props.parts.query).toEqual({ view: 'inventory', kind: 'part' })
    expect(bodies.props.history.gearId).toBeUndefined()
  })

  it('compares periods in the history', async () => {
    renderPage('/gear?tab=history')
    expect(await screen.findByText('history body')).toBeInTheDocument()
    const views = screen.getByRole('group', { name: 'History view' })
    await press(within(views).getByRole('button', { name: 'Comparisons' }))
    expect(await screen.findByText('analysis body')).toBeInTheDocument()
    expect(address()).toHaveTextContent('/gear?tab=analysis')
    expect(screen.getByRole('tab', { name: 'History' })).toHaveAttribute('aria-selected', 'true')
    await press(within(views).getByRole('button', { name: 'Timeline' }))
    expect(await screen.findByText('history body')).toBeInTheDocument()
  })

  it('reaches templates and the catalog where equipment is created', async () => {
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: 'Templates and catalog' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Manage catalog' }))
    expect(await screen.findByText('templates body')).toBeInTheDocument()
    expect(address()).toHaveTextContent('/gear?tab=templates')
    expect(typeof bodies.props.templates.onApply).toBe('function')
    expect(renderHook(useCatalogDrafts).result.current.capture).toBeUndefined()
    await user.click(screen.getByRole('button', { name: 'Templates and catalog' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Create a template from existing equipment' }))
    expect(renderHook(useCatalogDrafts).result.current.capture).toEqual({ selected: '', choices: {} })
  })

  it('counts what is open under the check of assignments, including possible duplicates', async () => {
    server.accounts['owner-a'].counts = { reviews: 2, proposals: 3, legacyConflicts: 1 }
    server.gear = [
      { id: 'a-bike', name: 'Alpha bike' },
      { id: 'dup-bike', name: 'Alpha bike' },
    ]
    server.duplicates = [
      ['a-bike', 'dup-bike'],
      ['a-bike', 'gone'],
    ]
    renderPage()
    const check = await screen.findByRole('button', { name: 'Check assignments 7 open cases' })
    await press(check)
    expect(await screen.findByText('review body')).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Equipment and parts recorded twice' })).toBeInTheDocument()
    expect(check).toHaveAttribute('aria-current', 'page')
    expect(address()).toHaveTextContent('/gear?tab=review')
  })

  // Addresses of earlier versions, of links in other pages and of the equipment page.
  it.each([
    ['?tab=home', 'Open maintenance', '?tab=home'],
    ['?tab=inventory&component=spare', 'parts body', '?tab=inventory&component=spare'],
    ['?tab=components&component=spare', 'parts body', '?tab=inventory&component=spare'],
    ['?component=spare', 'parts body', '?component=spare&tab=inventory'],
    ['?tab=costs&component=spare', 'parts body', '?tab=inventory&component=spare'],
    ['?tab=maintenance&care=log&focus=e1', 'maintenance body', '?tab=maintenance&care=log&focus=e1'],
    ['?tab=analysis&equipment=a-bike', 'analysis body', '?tab=analysis&equipment=a-bike'],
    ['?tab=templates', 'templates body', '?tab=templates'],
    ['?tab=review', 'review body', '?tab=review'],
    ['?tab=history&focus=op1', 'history body', '?tab=history&focus=op1'],
    ['?tab=unheard-of', 'Open maintenance', '?tab=unheard-of'],
  ])('opens the address %s', async (search, marker, current) => {
    renderPage(`/gear${search}`)
    expect(await screen.findByText(marker)).toBeInTheDocument()
    await waitFor(() => expect(address()).toHaveTextContent(`/gear${current}`))
    if (current.includes('component=')) expect(bodies.props.parts.selectedPartId).toBe('spare')
  })

  it.each([
    ['?tab=inventory', 'all'],
    ['?tab=inventory&place=available', 'available'],
    ['?tab=inventory&place=nowhere', 'all'],
  ])('opens the parts of %s on the place "%s"', async (search, place) => {
    renderPage(`/gear${search}`)
    expect(await screen.findByText('parts body')).toBeInTheDocument()
    expect(bodies.props.parts.place).toBe(place)
  })

  it('opens a notice of a free part in the account maintenance plan', async () => {
    renderPage('/gear?tab=wear&care=tasks&focus=n1&careFilter=all')
    expect(await screen.findByText('maintenance body')).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getByTestId('location')).toHaveTextContent(
        '/gear?tab=maintenance&care=tasks&focus=n1&careFilter=all',
      ),
    )
  })

  it('keeps adding a part to stock in the menu on phones', async () => {
    const user = userEvent.setup()
    renderPage()
    expect((await screen.findByRole('button', { name: 'Add part to stock' })).className).toContain('hidden')
    await user.click(screen.getByRole('button', { name: 'Templates and catalog' }))
    const item = await screen.findByRole('menuitem', { name: 'Add part to stock' })
    expect(item.className).toContain('md:hidden')
    await user.click(item)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
  })

  it('merges duplicates through the workshop with a preview that asks for the opening balance', async () => {
    renderPage('/gear?tab=review')
    fireEvent.click(await screen.findByRole('button', { name: 'keep Alpha bike' }))
    const dialog = await screen.findByRole('dialog')
    const preview = server.requests.find(r => r.path === '/gear/workshop/preview')
    expect(preview?.body).toMatchObject({
      revision: 'r1',
      changes: [{ kind: 'merge', order: 1, target: { kind: 'gear', id: 'dup-bike' }, data: { primaryId: 'a-bike' } }],
    })
    fireEvent.click(await within(dialog).findByRole('button', { name: /^Keep/ }))
    const confirm = await within(dialog).findByRole('button', { name: 'Apply change' })
    await waitFor(() => expect(confirm).toBeEnabled())
    fireEvent.click(confirm)
    await waitFor(() => expect(server.requests.some(r => r.path === '/gear/workshop/commit')).toBe(true))
    expect(server.requests.find(r => r.path === '/gear/workshop/commit')?.body).toMatchObject({
      decisions: { 'merge:dup-bike:opening:distance_m': 'primary' },
      digest: 'answered',
    })
    await waitFor(() => expect(server.merged).toBe(1))
  })
})
