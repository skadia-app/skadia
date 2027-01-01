import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { Segment, SegmentPerformance } from '@/api/segments'
import { OwnTimesList } from '@/components/SegmentDetail/OwnTimesList'
import { SegmentLoadError } from '@/components/SegmentDetail/SegmentLoadError'
import { SelectionBar } from '@/components/SegmentDetail/SelectionBar'
import { FASTEST_FIRST } from '@/lib/segmentSort'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import { useSegmentResults } from './useSegmentResults'

const fetchVersionsMock = vi.hoisted(() => vi.fn())
const fetchPerformancesMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/segments', async () => {
  const actual = await vi.importActual<typeof import('@/api/segments')>('@/api/segments')
  return {
    ...actual,
    fetchSegmentPerformances: fetchPerformancesMock,
    fetchSegmentVersions: fetchVersionsMock,
  }
})

function perf(overrides: Partial<SegmentPerformance> & { id: string }): SegmentPerformance {
  return {
    activity_id: `act-${overrides.id}`,
    comparable: true,
    elapsed_time_s: 300,
    moving_time_s: 300,
    started_at: '2026-05-10T10:00:00Z',
    sport_type: 'cycling',
    sub_type: 'road',
    leaderboard_sport_type: overrides.leaderboard_sport_type ?? overrides.sport_type ?? 'cycling',
    title: `Fahrt ${overrides.id}`,
    is_reverse: false,
    ...overrides,
  }
}

const segment = { id: 'seg-1', segment_type: 'standard', visibility: 'private' } as Segment

function Harness() {
  const { loaded, selection, own } = useSegmentResults(segment, 'viewer')
  const { resolved } = selection
  return (
    <div>
      {resolved && (
        <SelectionBar segment={segment} resolved={resolved} onChange={selection.change} onReset={selection.reset} />
      )}
      <output data-testid="changes">{own.versionChanges.join(',')}</output>
      <output data-testid="comparable">
        {own.times
          ?.filter(p => p.counts)
          .map(p => p.id)
          .join(',')}
      </output>
      <output data-testid="outdated">{String(own.isOutdated)}</output>
      {(loaded.isError || own.isError) && (
        <SegmentLoadError
          message="Fehler"
          onRetry={() => {
            loaded.retry()
            own.retry()
          }}
        />
      )}
      <OwnTimesList times={own.times} empty={<p>Leer</p>} hasRanking sort={FASTEST_FIRST} onSort={() => {}} />
    </div>
  )
}

function renderHarness(address = '') {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 5 * 60_000 } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/${address}`]}>
        <Harness />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { queryClient }
}
const field = (name: string) => screen.getByRole('combobox', { name })

describe('own times of the selection', () => {
  beforeEach(async () => {
    fetchPerformancesMock.mockReset()
    fetchVersionsMock.mockReset().mockResolvedValue({
      reference_version_id: 'ref',
      versions: [{ id: 'ref', leaderboard_group_id: 'group' }],
    })
    await i18n.changeLanguage('de')
  })

  it('marks rides that do not compare and draws lines only between groups', async () => {
    const change = '2026-03-01T00:00:00Z'
    fetchVersionsMock.mockResolvedValue({
      reference_version_id: 'ref',
      versions: [
        { id: 'first', leaderboard_group_id: 'other', valid_from_at: null },
        { id: 'changed', leaderboard_group_id: 'group', valid_from_at: change },
        { id: 'ref', leaderboard_group_id: 'group', valid_from_at: '2026-04-01T00:00:00Z', is_current: false },
        { id: 'future', leaderboard_group_id: 'future', valid_from_at: null },
      ],
    })
    fetchPerformancesMock.mockResolvedValue({
      performances: [
        perf({ id: 'old', comparable: false }),
        perf({ id: 'older', comparable: false }),
        perf({ id: 'same' }),
        perf({ id: 'ref' }),
        perf({ id: 'run', sport_type: 'running' }),
        perf({ id: 'run2', sport_type: 'running' }),
        perf({ id: 'run3', sport_type: 'running' }),
      ],
    })
    renderHarness()
    expect(await screen.findByRole('combobox', { name: 'Sportart' })).toHaveValue('cycling')
    expect(screen.getByTestId('comparable')).toHaveTextContent(/^same,ref$/)
    expect(screen.getByTestId('changes')).toHaveTextContent(new RegExp('^' + Date.parse(change) + '$'))
    expect(screen.getAllByRole('row', { name: /Andere Version/ })).toHaveLength(2)
  })

  it('keeps the comparison while both reads reload and after a failed reload', async () => {
    fetchPerformancesMock.mockResolvedValue({
      performances: [perf({ id: 'same' }), perf({ id: 'other', comparable: false })],
    })
    const { queryClient } = renderHarness()
    const expectCompared = () => {
      expect(screen.getByRole('row', { name: /Fahrt other.*Andere Version/ })).toBeInTheDocument()
      expect(screen.getByTestId('comparable')).toHaveTextContent(/^same$/)
    }
    await screen.findByText('Fahrt same')
    expectCompared()

    // The rides arrive first.
    let fail!: (error: Error) => void
    fetchPerformancesMock.mockResolvedValue({ performances: [perf({ id: 'same' })] })
    fetchVersionsMock.mockReturnValueOnce(
      new Promise((_, reject) => {
        fail = reject
      }),
    )
    invalidateSegmentResults(queryClient)
    await waitFor(() => expect(fetchVersionsMock).toHaveBeenCalledTimes(2))
    expectCompared()
    fail(new Error('unavailable'))
    await screen.findByRole('alert')
    expectCompared()

    fetchVersionsMock.mockResolvedValue({
      reference_version_id: 'next',
      versions: [{ id: 'next', leaderboard_group_id: 'new' }],
    })
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() => expect(screen.queryByText('Fahrt other')).toBeNull())
    expect(screen.queryByText('Andere Version')).toBeNull()
    expect(screen.getByTestId('comparable')).toHaveTextContent(/^same$/)
  })

  it.each([false, true])('shows the new periods after a change (list still loading: %s)', async listLoading => {
    const before = '2026-03-01T00:00:00Z'
    const after = '2026-04-01T00:00:00Z'
    const periods = (start: string) => ({
      versions: [
        { id: 'a', leaderboard_group_id: 'one', valid_from_at: null },
        { id: 'b', leaderboard_group_id: 'two', valid_from_at: start },
      ],
    })
    fetchVersionsMock.mockResolvedValue(periods(before))
    fetchPerformancesMock.mockResolvedValue({ performances: [perf({ id: 'old' })] })
    const { queryClient } = renderHarness()
    await waitFor(() => expect(screen.getByTestId('changes')).toHaveTextContent(String(Date.parse(before))))

    if (listLoading) {
      fetchVersionsMock.mockReturnValueOnce(new Promise(() => {}))
      void queryClient.refetchQueries({ queryKey: ['segment-versions'] })
      await waitFor(() => expect(fetchVersionsMock).toHaveBeenCalledTimes(2))
    }
    fetchVersionsMock.mockResolvedValue(periods(after))
    fetchPerformancesMock.mockResolvedValue({ performances: [perf({ id: 'new' })] })
    invalidateSegmentResults(queryClient)

    expect(await screen.findByText('Fahrt new')).toBeInTheDocument()
    expect(screen.getByTestId('changes')).toHaveTextContent(String(Date.parse(after)))
  })

  it('filters by the day the ride shows, whatever zone the browser is in', async () => {
    fetchPerformancesMock.mockResolvedValue({
      performances: [
        perf({ id: 'may-east', started_at: '2026-05-31T09:59:59Z', timezone: 'Pacific/Kiritimati' }),
        perf({ id: 'june-east', started_at: '2026-05-31T10:00:00Z', timezone: 'Pacific/Kiritimati' }),
        perf({ id: 'june-west', started_at: '2026-06-02T09:59:59Z', timezone: 'Pacific/Honolulu' }),
        perf({ id: 'june-old-format', started_at: '2026-05-31T18:30:00Z', timezone: 'UTC+06:00' }),
        perf({ id: 'later-west', started_at: '2026-06-02T10:00:00Z', timezone: 'Pacific/Honolulu' }),
      ],
    })
    renderHarness('?from=2026-06-01&to=2026-06-01')
    await screen.findByText('Fahrt june-east')
    expect(screen.getByTestId('comparable')).toHaveTextContent(/^june-east,june-west,june-old-format$/)
  })

  it('compares every ride when an older server does not say', async () => {
    fetchPerformancesMock.mockResolvedValue({ performances: [perf({ id: 'plain', comparable: undefined })] })
    renderHarness()
    await screen.findByText('Fahrt plain')
    expect(screen.getByTestId('comparable')).toHaveTextContent(/^plain$/)
    expect(screen.queryByText('Andere Version')).toBeNull()
  })

  it('falls back to default selection when recalculation removes the chosen sport', async () => {
    fetchPerformancesMock
      .mockResolvedValueOnce({
        performances: [
          perf({ id: 'c1', sport_type: 'cycling', title: 'Rad 1' }),
          perf({ id: 'r1', sport_type: 'running', title: 'Lauf 1' }),
          perf({ id: 'r2', sport_type: 'running', title: 'Lauf 2', is_reverse: true }),
        ],
        count: 3,
      })
      .mockResolvedValueOnce({
        performances: [
          perf({ id: 'r1', sport_type: 'running', title: 'Lauf 1' }),
          perf({ id: 'r2', sport_type: 'running', title: 'Lauf 2', is_reverse: true }),
        ],
        count: 2,
      })

    const { queryClient } = renderHarness()
    fireEvent.change(await screen.findByRole('combobox', { name: 'Sportart' }), { target: { value: 'cycling' } })
    expect(screen.getByText('Rad 1')).toBeInTheDocument()

    await queryClient.invalidateQueries({ queryKey: ['segment-performances', 'seg-1'] })

    await waitFor(() => expect(screen.getByText('Lauf 1')).toBeInTheDocument())
    // Only the directions of the remaining sport are left, and they can still be chosen.
    expect(screen.queryByRole('combobox', { name: 'Sportart' })).not.toBeInTheDocument()
    fireEvent.change(field('Richtung'), { target: { value: 'reverse' } })
    expect(screen.getByText('Lauf 2')).toBeInTheDocument()
    expect(screen.queryByText('Lauf 1')).not.toBeInTheDocument()
  })

  it('keeps the choice and the rides when loading them again fails', async () => {
    fetchPerformancesMock
      .mockResolvedValueOnce({ performances: [perf({ id: '1' }), perf({ id: '2', is_reverse: true })], count: 2 })
      .mockRejectedValueOnce(new Error('network error'))
    const { queryClient } = renderHarness()
    await screen.findByText('Fahrt 1')

    await queryClient.invalidateQueries({ queryKey: ['segment-performances', 'seg-1'] })

    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.getByText('Fahrt 1')).toBeInTheDocument()
    expect(field('Richtung')).toHaveValue('forward')
  })

  describe('with ranks from the server', () => {
    const ranked = (id: string, time: number, rank?: number, best?: number, more: Partial<SegmentPerformance> = {}) =>
      perf({
        id,
        elapsed_time_s: time,
        ranked: true,
        own_rank: rank,
        own_best_time_s: best,
        day: '2026-05-10',
        ...more,
      })
    const answers = (all: SegmentPerformance[], inPeriod: () => Promise<{ performances: SegmentPerformance[] }>) =>
      fetchPerformancesMock.mockImplementation((_id: string, query?: { from?: string; to?: string }) =>
        query?.from || query?.to ? inPeriod() : Promise.resolve({ performances: all }),
      )
    const year = '?from=2026-01-01&to=2026-12-31'
    const cells = (title: string) =>
      [...screen.getByText(title).closest('tr')!.querySelectorAll('td')].slice(0, 3).map(cell => cell.textContent)

    it('takes ranks from the answer for the period', async () => {
      answers([ranked('last', 48, 1, 48), ranked('this', 52, 2, 48)], async () => ({
        performances: [ranked('this', 52, 1, 52)],
      }))
      renderHarness(year)
      await screen.findByText('Fahrt this')
      expect(fetchPerformancesMock).toHaveBeenCalledWith(
        'seg-1',
        { from: '2026-01-01', to: '2026-12-31' },
        expect.any(AbortSignal),
      )
      expect(cells('Fahrt this')).toEqual(['1', '0:52', ''])
      expect(screen.queryByText('Fahrt last')).toBeNull()
    })

    it('keeps the sport of all times when the period has none of it', async () => {
      const rides = Array.from({ length: 10 }, (_, i) => ranked(`bike${i}`, 50 + i, i + 1, 50))
      const run = ranked('run', 90, 1, 90, { sport_type: 'running' })
      answers([...rides, run], async () => ({ performances: [run] }))
      renderHarness(year)
      expect(await screen.findByText('Leer')).toBeInTheDocument()
      expect(field('Sportart')).toHaveValue('cycling')
      fireEvent.change(field('Sportart'), { target: { value: 'running' } })
      expect(screen.getByText('Fahrt run')).toBeInTheDocument()
    })

    it('marks the old times while another period loads and after that failed', async () => {
      let settle!: { resolve: (rides: SegmentPerformance[]) => void; reject: () => void }
      answers(
        [ranked('last', 48, 1, 48), ranked('this', 52, 2, 48)],
        () =>
          new Promise((resolve, reject) => {
            settle = { resolve: performances => resolve({ performances }), reject: () => reject(new Error('offline')) }
          }),
      )
      renderHarness()
      await screen.findByText('Fahrt last')
      expect(screen.getByTestId('outdated')).toHaveTextContent('false')
      fireEvent.click(screen.getByRole('button', { name: 'Dieses Jahr' }))
      expect(cells('Fahrt this')).toEqual(['2', '0:52', '+0:04'])
      expect(screen.getByTestId('outdated')).toHaveTextContent('true')
      settle.reject()
      await screen.findByRole('alert')
      expect(screen.getByTestId('outdated')).toHaveTextContent('true')
      expect(screen.getByText('Fahrt last')).toBeInTheDocument()

      fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
      await waitFor(() => expect(fetchPerformancesMock).toHaveBeenCalledTimes(3))
      settle.resolve([ranked('this', 52, 1, 52)])
      await waitFor(() => expect(cells('Fahrt this')).toEqual(['1', '0:52', '']))
      expect(screen.getByTestId('outdated')).toHaveTextContent('false')
      expect(screen.queryByRole('alert')).toBeNull()
    })

    it('filters the answer of an older server itself and shows no rank', async () => {
      const mixed = [
        perf({ id: 'before', started_at: '2025-05-10T10:00:00Z' }),
        perf({ id: 'within', started_at: '2026-05-10T10:00:00Z' }),
      ]
      // Offer and period can come from different servers.
      answers([ranked('before', 48, 1, 48), ranked('within', 52, 2, 48)], async () => ({ performances: mixed }))
      renderHarness(year)
      await screen.findByText('Fahrt within')
      expect(screen.queryByText('Fahrt before')).toBeNull()
      expect(screen.queryByRole('columnheader', { name: 'Rang' })).toBeNull()
      expect(screen.getByText('1 Zeit')).toBeInTheDocument()
    })
  })
})
