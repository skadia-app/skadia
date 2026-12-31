import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { Link, MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'

import type { Device, DeviceActivity } from '@/api/hardware'
import { i18n } from '@/i18n/i18n'
import type { ModalConfig } from '@/lib/modal'

const mocks = vi.hoisted(() => ({ apiClient: vi.fn(), openModal: vi.fn() }))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))
vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: mocks.openModal }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

import DeviceDetailPage from './DeviceDetailPage'

const EMPTY = 'No activities for this device.'
const FAILED = 'Activities could not be loaded.'

const device = (id: string): Device => ({
  id,
  user_id: 'user-1',
  type: 'sensor',
  product_name: `Sensor ${id}`,
  first_seen_at: '2026-01-01T08:00:00Z',
  last_seen_at: '2026-01-02T08:00:00Z',
  activity_count: 0,
  created_at: '2026-01-01T08:00:00Z',
})

/** The newest activity first, as the server lists them. */
const recordings = (name: string, count: number): DeviceActivity[] =>
  Array.from({ length: count }, (_, i) => ({
    id: `${name}-${i + 1}`,
    title: `${name} ${i + 1}`,
    sport_type: 'cycling',
    started_at: new Date(Date.UTC(2026, 0, 1) - i * 3_600_000).toISOString(),
    distance_m: 1000,
  }))

let lists: Record<string, DeviceActivity[]>
let failing: (after: string | null) => boolean

const listRequests = () =>
  mocks.apiClient.mock.calls.map(([path]) => path as string).filter(path => path.includes('/activities'))

function answer(path: string): unknown {
  const url = new URL(path, 'http://localhost')
  const [, , id, activities] = url.pathname.split('/')
  if (url.pathname === '/hardware') return Object.keys(lists).map(device)
  if (id === 'merge') return undefined
  if (!activities) return device(id)
  const after = url.searchParams.get('after')
  if (failing(after)) throw new Error('synthetic failure')
  return lists[id].filter(a => !after || a.started_at < after).slice(0, 50)
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 300_000 } } })
  render(
    <QueryClientProvider client={client}>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={['/hardware/detail/a']}>
          <Link to="/hardware/detail/a">to a</Link>
          <Link to="/hardware/detail/b">to b</Link>
          <Routes>
            <Route path="/hardware/detail/:id" element={<DeviceDetailPage />} />
            <Route path="*" element={<p>elsewhere</p>} />
          </Routes>
        </MemoryRouter>
      </I18nextProvider>
    </QueryClientProvider>,
  )
}

const rows = () => screen.queryAllByRole('link', { name: /^(Ride|Walk) \d+/ })
const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
const go = (name: string) => fireEvent.click(screen.getByRole('link', { name }))

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
  lists = { a: recordings('Ride', 120), b: recordings('Walk', 2) }
  failing = () => false
  mocks.apiClient.mockImplementation(async (path: string) => answer(path))
})

it('still lists every loaded page after a visit to an activity', async () => {
  renderPage()
  await waitFor(() => expect(rows()).toHaveLength(50))
  click('Load more')
  await waitFor(() => expect(rows()).toHaveLength(100))

  fireEvent.click(rows()[0])
  expect(screen.getByText('elsewhere')).toBeInTheDocument()
  go('to a')
  await waitFor(() => expect(rows()).toHaveLength(100))
  expect(screen.queryByText(EMPTY)).not.toBeInTheDocument()
  expect(listRequests()).toHaveLength(2)

  click('Load more')
  await waitFor(() => expect(rows()).toHaveLength(120))
  expect(rows().map(row => row.getAttribute('href'))).toEqual(lists.a.map(a => `/activities/${a.id}`))
  expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument()
})

it('lists an activity once when its start changes between two pages', async () => {
  renderPage()
  await waitFor(() => expect(rows()).toHaveLength(50))
  // Ride 1 now starts between Ride 60 and Ride 61.
  const moved = { ...lists.a[0], started_at: new Date(Date.parse(lists.a[59].started_at) - 60_000).toISOString() }
  lists.a = [...lists.a.slice(1, 60), moved, ...lists.a.slice(60)]
  click('Load more')
  await waitFor(() => expect(rows()).toHaveLength(99))
  expect(rows().filter(row => row.getAttribute('href') === '/activities/Ride-1')).toHaveLength(1)
})

it('keeps the lists of two devices apart', async () => {
  renderPage()
  await waitFor(() => expect(rows()).toHaveLength(50))
  click('Load more')
  await waitFor(() => expect(rows()).toHaveLength(100))

  go('to b')
  await waitFor(() =>
    expect(rows().map(row => row.getAttribute('href'))).toEqual(['/activities/Walk-1', '/activities/Walk-2']),
  )
  go('to a')
  await waitFor(() => expect(rows()).toHaveLength(100))
  expect(rows()[0]).toHaveAttribute('href', '/activities/Ride-1')
})

it('says that a device has no activities only when that is known', async () => {
  lists.a = []
  failing = () => true
  renderPage()
  expect(await screen.findByRole('alert')).toHaveTextContent(FAILED)
  expect(screen.queryByText(EMPTY)).not.toBeInTheDocument()

  failing = () => false
  click('Try again')
  expect(await screen.findByText(EMPTY)).toBeInTheDocument()
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
})

it('keeps the list when the next page fails and goes on from there', async () => {
  failing = after => after !== null
  renderPage()
  await waitFor(() => expect(rows()).toHaveLength(50))
  click('Load more')
  expect(await screen.findByRole('alert')).toHaveTextContent(FAILED)
  expect(rows()).toHaveLength(50)

  failing = () => false
  click('Try again')
  await waitFor(() => expect(rows()).toHaveLength(100))
  expect(listRequests().filter(path => !path.includes('after'))).toHaveLength(1)
})

it('reads the activities of the target again after a merge', async () => {
  renderPage()
  go('to b')
  await waitFor(() => expect(rows()).toHaveLength(2))
  go('to a')
  await waitFor(() => expect(rows()).toHaveLength(50))

  click('Merge')
  await screen.findByRole('option', { name: 'Sensor b' })
  fireEvent.change(screen.getByRole('combobox'), { target: { value: 'b' } })
  fireEvent.click(screen.getAllByRole('button', { name: 'Merge' })[1])
  lists.b = recordings('Walk', 3)
  const { buttons } = mocks.openModal.mock.calls[0][0] as ModalConfig
  buttons.find(button => button.variant === 'destructive')!.onClick()
  await screen.findByText('elsewhere')

  go('to b')
  await waitFor(() => expect(rows()).toHaveLength(3))
})
