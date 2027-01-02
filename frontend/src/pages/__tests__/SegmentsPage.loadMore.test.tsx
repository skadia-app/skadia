import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchSegments, type Segment } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import { answerLater, failLater, settle, stubVisibleListEnd } from '@/test/intersectionObserver'
import SegmentsPage from '../SegmentsPage'

vi.mock('@/api/segments', async original => ({
  ...(await original<typeof import('@/api/segments')>()),
  fetchSegments: vi.fn(),
}))
vi.mock('@/api/auth', () => ({ getMe: vi.fn().mockResolvedValue({ user_id: 'user-1', is_admin: false }) }))
vi.mock('@/lib/globalSportSettings', () => ({
  useGlobalSportSettings: () => ({ hideUnused: false, getSportColor: (_: string, fallback: string) => fallback }),
}))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: { features: {} } }) }))
vi.mock('@/hooks/useSegmentRecalculation', () => ({
  useSegmentRecalculation: () => ({ start: vi.fn(), isRecomputing: () => false }),
}))
vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: vi.fn() }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/SegmentEditorModal', () => ({ default: () => null }))
vi.mock('@/components/SegmentEditModal', () => ({ default: () => null }))

type Query = NonNullable<Parameters<typeof fetchSegments>[0]>
type Reply = Awaited<ReturnType<typeof fetchSegments>>

const page = (name: string, next?: string) =>
  ({
    segments: [
      {
        id: name,
        name,
        sport_group: 'bike',
        segment_type: 'climb',
        course_kind: 'line',
        visibility: 'public',
        distance_m: 1000,
      } as unknown as Segment,
    ],
    has_more: !!next,
    next_cursor: next,
  }) as Reply
const cursors = () => vi.mocked(fetchSegments).mock.calls.map(([query]) => query?.cursor)
const answer = (reply: (query: Query) => Promise<Reply>) =>
  vi.mocked(fetchSegments).mockImplementation(query => reply(query ?? {}))
/** Three pages with one segment each; the last two fail while `broken` is set. */
let broken: boolean
const names = ['Example climb one', 'Example climb two', 'Example climb three']
const threePages = ({ cursor }: Query) => {
  if (broken && cursor) return failLater()
  const index = cursor ? Number(cursor) : 0
  return answerLater(page(names[index], index < 2 ? String(index + 1) : undefined))
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/segments']}>
        <SegmentsPage />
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
  vi.mocked(fetchSegments).mockReset()
})

describe('SegmentsPage loading more', () => {
  it('keeps the segments and the selection when the next page fails and loads on after a retry', async () => {
    renderPage()
    await settle()
    expect(screen.getByText(names[0])).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('segmentsList.loadError'))
    expect(cursors()).toEqual([undefined, '1'])

    fireEvent.click(screen.getByRole('button', { name: i18n.t('segmentsList.actions.select') }))
    fireEvent.click(screen.getByText(names[0]))
    retry()
    await settle()
    expect(cursors()).toEqual([undefined, '1', '1'])

    broken = false
    retry()
    await settle()
    for (const name of names) expect(screen.getByText(name)).toBeInTheDocument()
    expect(cursors()).toEqual([undefined, '1', '1', '1', '2'])
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getByText(i18n.t('segmentsList.selection.selected', { count: 1 }))).toBeInTheDocument()
  })

  it('shows the error page when the first page fails and loads on after a retry', async () => {
    answer(failLater)
    renderPage()
    await settle()
    expect(screen.getByText(i18n.t('segmentsList.loadError'))).toBeInTheDocument()
    expect(screen.queryByPlaceholderText(i18n.t('segmentsList.filters.searchPlaceholder'))).not.toBeInTheDocument()

    broken = false
    answer(threePages)
    retry()
    await settle()
    for (const name of names) expect(screen.getByText(name)).toBeInTheDocument()
  })

  it('keeps the segments when a background refresh fails', async () => {
    answer(() => answerLater(page(names[0])))
    const client = renderPage()
    await settle()
    answer(failLater)
    await act(() => client.invalidateQueries({ queryKey: ['segments'] }))
    await settle()
    expect(screen.getByText(names[0])).toBeInTheDocument()
    expect(screen.getByRole('alert')).toBeInTheDocument()

    answer(() => answerLater(page('Renamed climb')))
    retry()
    await settle()
    expect(screen.getByText('Renamed climb')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('starts cleanly with another filter after a failure', async () => {
    renderPage()
    await settle()
    let deliver = (_: Reply) => {}
    answer(query =>
      query.sport_group === 'bike' && !query.cursor
        ? new Promise(resolve => {
            deliver = resolve
          })
        : threePages(query),
    )
    fireEvent.change(screen.getByDisplayValue(i18n.t('segmentsList.filters.allSports')), { target: { value: 'bike' } })
    await settle()
    expect(screen.queryByText(names[0])).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    broken = false
    await act(async () => deliver(page('Another first climb', '2')))
    await settle()
    expect(screen.getByText('Another first climb')).toBeInTheDocument()
    expect(screen.getByText(names[2])).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('reports a missing connection and reads the list when it is back', async () => {
    onlineManager.setOnline(false)
    answer(failLater)
    renderPage()
    expect(await screen.findByText(i18n.t('segmentsList.loadError'))).toBeInTheDocument()

    answer(threePages)
    act(() => onlineManager.setOnline(true))
    expect(await screen.findByText(names[0])).toBeInTheDocument()
  })
})
