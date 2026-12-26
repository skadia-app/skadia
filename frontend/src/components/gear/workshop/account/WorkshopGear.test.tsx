import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { WorkshopRow, WorkshopView } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { createWorkshopServer, fakeRow } from '@/test/workshopFakeServer'
import { WorkshopGear } from './WorkshopGear'

const apiClient = vi.hoisted(() => vi.fn())
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient,
}))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useAccountCurrency: () => 'EUR',
}))
vi.mock('./openReviews', () => ({ useOpenReviews: () => 0 }))

beforeEach(async () => {
  localStorage.clear()
  // A narrow screen opens a part in a dialog instead of beside the list.
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }))
  await i18n.changeLanguage('en')
})

// Short pages leave a list incomplete without rendering a hundred rows.
const PAGE_ROWS = 3

async function inventory(rows: WorkshopRow[], search = '', beforePage?: (query: URLSearchParams) => Promise<void>) {
  const server = createWorkshopServer({ owner: { rows, zone: 'UTC' } }, () => 'owner')
  const head = await server.handle<WorkshopView>('/gear/workshop?limit=1')
  apiClient.mockImplementation(async (path: string, options?: object) => {
    const url = new URL(path, 'http://test')
    await beforePage?.(url.searchParams)
    if (Number(url.searchParams.get('limit')) > PAGE_ROWS) url.searchParams.set('limit', String(PAGE_ROWS))
    return server.handle(`${url.pathname}${url.search}`, options)
  })
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[`/gear?tab=inventory&component=${rows[0].target.id}${search}`]}>
        <WorkshopGear view={head} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return server
}

/** Fails the first read of a list with details, as the complete inventory needs them. */
function failFirstDetail() {
  let failed = false
  return async (query: URLSearchParams) => {
    if (!query.get('detail') || failed) return
    failed = true
    throw new ApiError(400, 'inventory unavailable')
  }
}

const wheel = fakeRow('part', 'wheel', 'Touring wheel', 'bike.wheel')
wheel.identity!.definition.template = {
  key: 'wheel',
  labels: { de: 'Laufrad', en: 'Wheel' },
  slots: [{ key: 'tire', componentType: 'bike.tire' }],
}

it.each(['', '&asOf=2025-01-15'])(
  'waits for all assembly children beyond the visible inventory page %s',
  async search => {
    const rows = Array.from({ length: PAGE_ROWS - 1 }, (_, index) =>
      fakeRow('part', `spare-${index}`, `Spare ${index}`, 'bike.chain'),
    )
    const tire = fakeRow('part', 'tire', 'Touring tire', 'bike.tire')
    const mounted = { ...tire.today, parentId: 'wheel', slot: 'tire', free: false }
    if (search) tire.at = mounted
    else tire.today = mounted
    let release!: () => void
    const hold = new Promise<void>(resolve => {
      release = resolve
    })
    const server = await inventory([wheel, ...rows, tire], search, async query => {
      if (query.has('cursor')) await hold
    })
    const assembly = within(await screen.findByRole('region', { name: 'Assembly' }))
    expect(assembly.queryByText('No parts attached yet.')).toBeNull()
    expect(assembly.getByRole('status')).toBeTruthy()
    release()
    const child = await assembly.findByRole('button', { name: 'Touring tire' })
    const cursors = server.calls
      .map(call => new URL(call.path, 'http://test').searchParams)
      .filter(query => query.has('cursor'))
    expect(cursors.filter(query => query.has('asOf') === !!search)).toHaveLength(1)
    if (search) expect(cursors.some(query => query.get('asOf') === '2025-01-15')).toBe(true)
    fireEvent.click(child)
    expect(await screen.findByRole('heading', { name: 'Touring tire' })).toBeTruthy()
  },
)

it('shows an empty assembly once the inventory confirms that no parts are mounted', async () => {
  await inventory([wheel])
  const assembly = within(await screen.findByRole('region', { name: 'Assembly' }))
  expect(await assembly.findByText('No parts attached yet.')).toBeTruthy()
})

it('can retry loading an imported assembly before its children reveal what it holds', async () => {
  const imported = fakeRow('part', 'hub', 'Stored hub', 'bike.hub')
  const child = fakeRow('part', 'cassette', 'Cassette', 'bike.cassette')
  child.today = { ...child.today, parentId: imported.target.id, free: false }
  await inventory([imported, child], '', failFirstDetail())
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(await dialog.findByRole('button', { name: i18n.t('common.retry') }))
  const assembly = within(await dialog.findByRole('region', { name: 'Assembly' }))
  expect(assembly.getByRole('button', { name: 'Cassette' })).toBeTruthy()
})

it.each([0, PAGE_ROWS])(
  'reuses the historical mounting list or limits the lookup to the chain’s bike with %i spares',
  async count => {
    const chain = fakeRow('part', 'chain', 'Trail chain', 'bike.chain')
    chain.at = { ...chain.at, state: 'mounted', gearId: 'bike', free: false }
    const spares = Array.from({ length: count }, (_, index) =>
      fakeRow('part', `spare-${index}`, `Spare ${index}`, 'bike.chain'),
    )
    let release!: () => void
    const hold = new Promise<void>(resolve => {
      release = resolve
    })
    const snapshots: string[] = []
    await inventory([chain, ...spares], '&asOf=2025-01-15', async query => {
      if (!query.has('asOf') || !['inventory', 'equipment'].includes(query.get('view') ?? '')) return
      snapshots.push(query.get('gear') ?? query.get('mount') ?? 'unknown')
      if (query.get('mount') === 'asOf' && !query.has('gear')) await hold
    })
    const dialog = within(await screen.findByRole('dialog'))
    await dialog.findByRole('heading', { name: 'Trail chain' })
    expect(snapshots).toEqual(['asOf'])
    release()
    await screen.findByText('Trail chain', { selector: 'button' })
    expect(dialog.queryByRole('region', { name: 'Assembly' })).toBeNull()
    expect(snapshots).toEqual(count ? ['asOf', 'bike'] : ['asOf'])
  },
)

it('retries a failed inventory read before claiming that an assembly is empty', async () => {
  await inventory([wheel], '', failFirstDetail())
  const assembly = within(await screen.findByRole('region', { name: 'Assembly' }))
  expect(assembly.queryByText('No parts attached yet.')).toBeNull()
  fireEvent.click(await assembly.findByRole('button', { name: i18n.t('common.retry') }))
  expect(await assembly.findByText('No parts attached yet.')).toBeTruthy()
})

it('records a reading for the selected part and series through preview and commit', async () => {
  const part = fakeRow('part', 'tire', 'Touring tire', 'bike.tire')
  part.today = { ...part.today, reminders: true }
  const tread = {
    id: 'depth',
    operationId: 'depth-op',
    target: part.target,
    key: 'tread',
    name: 'Tread depth',
    unit: 'mm',
    direction: 'decreasing' as const,
    limit: 2,
  }
  part.care = {
    tasks: null,
    definitions: null,
    forecasts: null,
    series: [{ ...tread, id: 'other', operationId: 'width-op', key: 'width', name: 'Width' }, tread],
    measurements: [
      {
        ...tread,
        latest: { id: 'previous', seriesId: tread.id, at: '2025-02-01T10:00:00Z', order: 1, value: 1.8 },
        warning: true,
      },
    ],
  }
  const server = await inventory([part])
  fireEvent.click(await screen.findByRole('button', { name: 'Record a reading for Tread depth' }))
  expect(await screen.findByLabelText('Measurement series')).toHaveValue(tread.id)
  fireEvent.change(screen.getByLabelText('Reading in mm'), { target: { value: '1.6' } })
  fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Apply change' }))
  await waitFor(() => expect(server.operations()).toHaveLength(1))
  const change = {
    kind: 'service',
    target: part.target,
    data: { service: { point: { seriesId: tread.id, value: 1.6 } } },
  }
  expect(server.commits()).toMatchObject([{ body: { changes: [change] } }])
  expect(server.operations()[0]).toMatchObject(change)
})
