import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { listRoutes, type ListRoutesResponse } from '@/api/routes'
import { i18n } from '@/i18n/i18n'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import { answerLater, failLater, settle, stubVisibleListEnd } from '@/test/intersectionObserver'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import RoutesPage from './RoutesPage'

vi.mock('@/api/routes', async original => ({
  ...(await original<typeof import('@/api/routes')>()),
  listRoutes: vi.fn(),
}))
vi.mock('@/components/GpxPreview', () => ({ RoutesGpxPreview: () => null }))
vi.mock('@/hooks/useGpxPreview', () => ({ useGpxPreview: () => ({ restore: vi.fn() }) }))
vi.mock('@/components/routes/OpenSportRoutes', () => ({ OpenSportRoutes: () => null }))
vi.mock('@/providers/UserProvider', () => ({
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => 'user-1',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

type Query = NonNullable<Parameters<typeof listRoutes>[0]>

const page = (name: string, offset: number, total: number): ListRoutesResponse => ({
  routes: [{ ...makeFakeRoute(), id: name, name }],
  total,
  offset,
  limit: 50,
})
const offsets = () => vi.mocked(listRoutes).mock.calls.map(([query]) => query?.offset)
const answer = (reply: (query: Query) => Promise<ListRoutesResponse>) =>
  vi.mocked(listRoutes).mockImplementation(query => reply(query ?? {}))
/** Three pages with one route each; the last two fail while `broken` is set. */
let broken: boolean
const names = ['Example loop one', 'Example loop two', 'Example loop three']
const threePages = ({ offset = 0 }: Query) =>
  broken && offset > 0 ? failLater() : answerLater(page(names[offset], offset, 3))

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/routes']}>
        <ToastProvider>
          <ModalProvider>
            <RoutesPage />
          </ModalProvider>
        </ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}
const retry = () => fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))

beforeEach(async () => {
  await i18n.changeLanguage('en')
  broken = true
  stubVisibleListEnd()
  answer(threePages)
})
afterEach(() => {
  onlineManager.setOnline(true)
  vi.unstubAllGlobals()
  vi.resetAllMocks()
})

describe('RoutesPage loading more', () => {
  it('keeps the routes when the next page fails and loads on after a retry', async () => {
    renderPage()
    await settle()
    expect(screen.getByText(names[0])).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('routesPage.loadError'))
    expect(offsets()).toEqual([0, 1])

    retry()
    await settle()
    expect(offsets()).toEqual([0, 1, 1])

    broken = false
    retry()
    await settle()
    for (const name of names) expect(screen.getByText(name)).toBeInTheDocument()
    expect(offsets()).toEqual([0, 1, 1, 1, 2])
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('shows the error page when the first page fails and loads on after a retry', async () => {
    answer(failLater)
    renderPage()
    await settle()
    expect(screen.getByText(i18n.t('routesPage.loadError'))).toBeInTheDocument()
    expect(screen.queryByPlaceholderText(i18n.t('routesPage.filters.searchPlaceholder'))).not.toBeInTheDocument()

    broken = false
    answer(threePages)
    retry()
    await settle()
    for (const name of names) expect(screen.getByText(name)).toBeInTheDocument()
  })

  it('keeps the routes when a background refresh fails', async () => {
    answer(() => answerLater(page(names[0], 0, 1)))
    const client = renderPage()
    await settle()
    answer(failLater)
    await act(() => client.invalidateQueries({ queryKey: ['routes'] }))
    await settle()
    expect(screen.getByText(names[0])).toBeInTheDocument()
    expect(screen.getByRole('alert')).toBeInTheDocument()

    answer(() => answerLater(page('Renamed loop', 0, 1)))
    retry()
    await settle()
    expect(screen.getByText('Renamed loop')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('starts cleanly with another sorting after a failure', async () => {
    renderPage()
    await settle()
    let deliver = (_: ListRoutesResponse) => {}
    answer(query =>
      query.sort === 'name' && !query.offset
        ? new Promise(resolve => {
            deliver = resolve
          })
        : threePages(query),
    )
    fireEvent.change(screen.getByDisplayValue(i18n.t('routesPage.sort.created_at')), { target: { value: 'name' } })
    await settle()
    expect(screen.queryByText(names[0])).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    broken = false
    await act(async () => deliver(page('Another first loop', 0, 2)))
    await settle()
    expect(screen.getByText('Another first loop')).toBeInTheDocument()
    expect(screen.getByText(names[1])).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('reports a missing connection and reads the list when it is back', async () => {
    onlineManager.setOnline(false)
    answer(failLater)
    renderPage()
    expect(await screen.findByText(i18n.t('routesPage.loadError'))).toBeInTheDocument()

    answer(threePages)
    act(() => onlineManager.setOnline(true))
    expect(await screen.findByText(names[0])).toBeInTheDocument()
  })

  it('says that it loads while all pages are read again after a failure', async () => {
    renderPage()
    await settle()
    expect(screen.getByRole('alert')).toBeInTheDocument()

    answer(() => new Promise(() => {}))
    act(() => onlineManager.setOnline(false))
    act(() => onlineManager.setOnline(true))
    await settle()
    expect(screen.getByText(names[0])).toBeInTheDocument()
    expect(screen.getByText(i18n.t('routesPage.pagination.loadingMore'))).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
