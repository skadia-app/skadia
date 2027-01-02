import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { ActivitiesResponse, Activity } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { answerLater, failLater, settle, stubVisibleListEnd } from '@/test/intersectionObserver'

const mocks = vi.hoisted(() => ({ apiClient: vi.fn(), apiFetch: vi.fn() }))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))
vi.mock('@/lib/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/auth')>()),
  apiFetch: mocks.apiFetch,
}))
vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn(), removeToast: vi.fn(), clearGroup: vi.fn() }),
}))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'user-1',
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

import ActivitiesPage from './ActivitiesPage'

const ride = {
  id: 'act-1',
  title: 'Synthetic ride one',
  sport_type: 'cycling',
  started_at: '2026-01-02T08:00:00Z',
  elapsed_time_s: 3600,
  distance_m: 20000,
  tags: [],
  has_gps: true,
} as unknown as Activity

const page = (activities: Activity[], next: string | null = null): ActivitiesResponse =>
  ({ activities, next_cursor: next, total: activities.length }) as ActivitiesResponse

let answer: (params: URLSearchParams) => Promise<ActivitiesResponse>

const listRequests = () =>
  mocks.apiClient.mock.calls
    .map(([path]) => path as string)
    .filter(path => path.startsWith('/activities?'))
    .map(path => new URLSearchParams(path.slice(path.indexOf('?') + 1)))

function renderPage(search = '', staleTime = 0) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime } } })
  render(
    <QueryClientProvider client={qc}>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={[`/activities${search}`]}>
          <ActivitiesPage />
        </MemoryRouter>
      </I18nextProvider>
    </QueryClientProvider>,
  )
  return qc
}

/** Three pages with one ride each. */
const titles = ['Synthetic ride one', 'Synthetic ride two', 'Synthetic ride three']
const threePages = (params: URLSearchParams) => {
  const index = Number(params.get('cursor') ?? 0)
  const next = index < 2 ? String(index + 1) : null
  return answerLater({ ...page([{ ...ride, id: `act-${index}`, title: titles[index] }], next), total: 60 })
}
const pageInput = () => screen.getByRole('spinbutton')

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.clearAllMocks()
  sessionStorage.clear()
  answer = () => Promise.resolve(page([ride]))
  mocks.apiClient.mockImplementation((path: string) => {
    if (path.startsWith('/activities?')) return answer(new URLSearchParams(path.slice(path.indexOf('?') + 1)))
    if (path.startsWith('/fusion-queue')) return Promise.resolve({ cases: [], total: 0, computing: false })
    return Promise.resolve([])
  })
  mocks.apiFetch.mockImplementation(() => Promise.resolve(new Response('[]', { status: 200 })))
})

afterEach(() => {
  onlineManager.setOnline(true)
  vi.unstubAllGlobals()
})

describe('ActivitiesPage list states', () => {
  it('says that the list is loading', async () => {
    answer = () => new Promise(() => {})
    renderPage()
    expect(await screen.findByRole('status')).toHaveTextContent(i18n.t('activities.page.loading'))
  })

  it('shows a failed load and reads the list again on request', async () => {
    answer = () => Promise.reject(new Error('boom'))
    renderPage()
    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('activities.page.loadFailed'))

    answer = () => Promise.resolve(page([ride]))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    expect(await screen.findByText('Synthetic ride one')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('points a new account to the import', async () => {
    answer = () => Promise.resolve(page([]))
    renderPage()
    expect(await screen.findByText(i18n.t('activities.page.empty'))).toBeInTheDocument()
    expect(screen.getByRole('link', { name: i18n.t('activities.page.importLink') })).toHaveAttribute(
      'href',
      '/imports?view=import',
    )
  })

  it('offers to reset filters and search when nothing matches', async () => {
    answer = params => Promise.resolve(page(params.has('has_gps') || params.has('search') ? [] : [ride]))
    renderPage('?gps=true&q=nothing')
    expect(await screen.findByText(i18n.t('activities.page.noMatches'))).toBeInTheDocument()
    expect(screen.queryByText(i18n.t('activities.page.empty'))).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: i18n.t('activityOperations.filters.reset') }))
    expect(await screen.findByText('Synthetic ride one')).toBeInTheDocument()
    expect(screen.getByPlaceholderText(i18n.t('activities.search.placeholder'))).toHaveValue('')
    expect(listRequests().at(-1)?.has('has_gps')).toBe(false)
    expect(listRequests().at(-1)?.has('search')).toBe(false)
  })

  it('does not call the account empty while the reset list is still loading', async () => {
    answer = params => (params.has('has_gps') ? Promise.resolve(page([])) : new Promise(() => {}))
    renderPage('?gps=true')
    fireEvent.click(await screen.findByRole('button', { name: i18n.t('activityOperations.filters.reset') }))
    await settle()
    expect(screen.getByRole('status')).toHaveTextContent(i18n.t('activities.page.loading'))
    expect(screen.queryByText(i18n.t('activities.page.empty'))).not.toBeInTheDocument()
  })

  it('loads a failed next page again only on request', async () => {
    stubVisibleListEnd()
    answer = params => (params.has('cursor') ? failLater() : Promise.resolve(page([ride], 'next')))
    renderPage()
    await screen.findByText('Synthetic ride one')
    fireEvent.click(screen.getByTitle(i18n.t('activities.pageSize.infinite')))

    const nextPageRequests = () => listRequests().filter(params => params.has('cursor')).length
    await settle()
    expect(nextPageRequests()).toBe(1)
    expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('activities.page.loadFailed'))
    expect(screen.getByText('Synthetic ride one')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    await settle()
    expect(nextPageRequests()).toBe(2)

    answer = params =>
      Promise.resolve(page(params.has('cursor') ? [{ ...ride, id: 'act-2', title: 'Synthetic ride two' }] : [ride]))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    expect(await screen.findByText('Synthetic ride two')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('does not count rows of the previous list as all rows of the new one', async () => {
    stubVisibleListEnd()
    answer = params => (params.has('search') ? new Promise(() => {}) : answerLater(page([ride])))
    renderPage()
    await screen.findByText('Synthetic ride one')
    fireEvent.click(screen.getByTitle(i18n.t('activities.pageSize.infinite')))
    await settle()
    expect(screen.getByText(i18n.t('activities.infiniteScroll.allLoaded', { total: '1' }))).toBeInTheDocument()

    vi.useFakeTimers()
    fireEvent.change(screen.getByPlaceholderText(i18n.t('activities.search.placeholder')), { target: { value: 'two' } })
    act(() => vi.advanceTimersByTime(300))
    vi.useRealTimers()
    await settle()
    expect(listRequests().at(-1)?.get('search')).toBe('two')
    expect(screen.queryByText(/Aktivitäten geladen/)).not.toBeInTheDocument()
    expect(screen.queryByText(i18n.t('activities.page.total', { total: '1' }))).not.toBeInTheDocument()
  })

  it('reports a failed jump to a page and repeats it on request', async () => {
    answer = params => (params.get('cursor') === '1' ? failLater() : threePages(params))
    renderPage()
    await screen.findByText(titles[0])
    fireEvent.change(pageInput(), { target: { value: '3' } })
    fireEvent.keyDown(pageInput(), { key: 'Enter' })
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('activities.pagination.jumpFailed', { page: 3 }))
    expect(screen.getByText(titles[0])).toBeInTheDocument()
    expect(pageInput()).toHaveValue(1)

    answer = threePages
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    expect(await screen.findByText(titles[2])).toBeInTheDocument()
    expect(pageInput()).toHaveValue(3)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('reports a failed background refresh of a page and keeps its rows', async () => {
    const qc = renderPage()
    await screen.findByText(titles[0])
    answer = failLater
    await act(() => qc.invalidateQueries({ queryKey: ['activities'] }))
    await settle()
    expect(screen.getByText(titles[0])).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('activities.page.loadFailed'))

    answer = threePages
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    await settle()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('reports a page from the address once when the list fails as well', async () => {
    answer = failLater
    renderPage('?page=3')
    await settle()
    expect(screen.getAllByRole('alert')).toHaveLength(1)
    expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('activities.page.loadFailed'))

    answer = threePages
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    expect(await screen.findByText(titles[0])).toBeInTheDocument()
    await settle()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(pageInput()).toHaveValue(1)
  })

  it('goes back to the last page with rows when the list got shorter', async () => {
    answer = threePages
    const qc = renderPage()
    await screen.findByText(titles[0])
    fireEvent.change(pageInput(), { target: { value: '3' } })
    fireEvent.keyDown(pageInput(), { key: 'Enter' })
    await screen.findByText(titles[2])

    // The rides of the second and third page are gone. The first page is shown from
    // the cache at first, so the new title tells when its new answer is there.
    const left = { ...ride, id: 'act-0', title: 'Synthetic ride left over' }
    answer = params => answerLater({ ...page(params.has('cursor') ? [] : [left]), total: 1 })
    await act(() => qc.invalidateQueries({ queryKey: ['activities'] }))
    expect(await screen.findByText(left.title)).toBeInTheDocument()
    expect(pageInput()).toHaveValue(1)
    expect(screen.queryByText(i18n.t('activities.page.noMatches'))).not.toBeInTheDocument()
  })

  it('starts a search on page one, also when its answer for the old page is still cached', async () => {
    // A search finds only the first page; the last page of the whole list is past its end.
    answer = params =>
      params.has('search') ? answerLater({ ...page(params.has('cursor') ? [] : [ride]), total: 1 }) : threePages(params)
    // As in the app, an answer counts as current for some minutes.
    renderPage('', 5 * 60 * 1000)
    await screen.findByText(titles[0])
    const goToPageThree = async () => {
      fireEvent.change(pageInput(), { target: { value: '3' } })
      fireEvent.keyDown(pageInput(), { key: 'Enter' })
      await screen.findByText(titles[2])
    }
    const search = async (value: string) => {
      fireEvent.change(screen.getByPlaceholderText(i18n.t('activities.search.placeholder')), { target: { value } })
      // The search starts after a pause in typing.
      await act(() => new Promise<void>(resolve => setTimeout(resolve, 320)))
      await settle()
    }

    await goToPageThree()
    await search('one')
    expect(pageInput()).toHaveValue(1)
    await search('')
    await goToPageThree()
    await search('one')
    expect(pageInput()).toHaveValue(1)
    expect(screen.getByText(titles[0])).toBeInTheDocument()
  })

  it('reports a missing connection and reads the list when it is back', async () => {
    onlineManager.setOnline(false)
    answer = failLater
    renderPage()
    expect(await screen.findByText(i18n.t('activities.page.loadFailed'))).toBeInTheDocument()

    answer = threePages
    act(() => onlineManager.setOnline(true))
    expect(await screen.findByText(titles[0])).toBeInTheDocument()
  })
})
