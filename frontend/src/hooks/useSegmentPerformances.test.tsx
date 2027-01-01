import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { Segment, SegmentPerformance } from '@/api/segments'
import { OwnTimesList } from '@/components/SegmentDetail/OwnTimesList'
import { SegmentLoadError } from '@/components/SegmentDetail/SegmentLoadError'
import { SegmentPerformanceFilters } from '@/components/SegmentDetail/SegmentPerformanceFilters'
import { FASTEST_FIRST } from '@/lib/segmentSort'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import { useSegmentPerformances } from './useSegmentPerformances'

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

function Harness({
  segmentId = 'seg-1',
  segment,
  dateFrom,
  dateTo,
}: {
  segmentId?: string
  segment?: Partial<Segment>
  dateFrom?: string
  dateTo?: string
}) {
  const state = useSegmentPerformances({
    segmentId,
    viewerId: 'viewer',
    segment: segment as Segment | undefined,
    dateFrom,
    dateTo,
  })
  return (
    <div>
      {!state.isLoading && (
        <SegmentPerformanceFilters
          segment={segment as Segment | undefined}
          sportOptions={state.sportOptions}
          selectedSport={state.selectedSport}
          onSelectSport={state.selectSport}
          directionOptions={state.directionOptions}
          selectedDirection={state.selectedDirection}
          onSelectDirection={state.selectDirection}
        />
      )}
      <output data-testid="changes">{state.versionChanges.join(',')}</output>
      <output data-testid="comparable">
        {state.visiblePerformances
          .filter(p => p.counts)
          .map(p => p.id)
          .join(',')}
      </output>
      <output data-testid="outdated">{String(state.isOutdated)}</output>
      {state.isError && <SegmentLoadError message="Fehler" onRetry={state.refetch} />}
      <OwnTimesList
        times={state.hasResults ? state.visiblePerformances : undefined}
        hasOwnTimes={!!state.hasOwnTimes}
        hasRanking
        sort={FASTEST_FIRST}
        onSort={() => {}}
        isLoading={state.isLoading}
      />
    </div>
  )
}

function renderHarness(props: Parameters<typeof Harness>[0] = {}) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 5 * 60_000 } } })
  const utils = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <Harness {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { ...utils, queryClient }
}

describe('useSegmentPerformances + SegmentPerformanceFilters', () => {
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
    expect(await screen.findByRole('radio', { name: 'Radfahren (4)' })).toHaveAttribute('aria-checked', 'true')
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
    renderHarness({ dateFrom: '2026-06-01', dateTo: '2026-06-01' })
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

  it('offers both directions even on a one-way segment with old reverse rides, and none on a lap course', async () => {
    fetchPerformancesMock.mockResolvedValue({
      performances: [
        perf({ id: '1', is_reverse: false, started_at: '2026-05-01T10:00:00Z' }),
        perf({ id: '2', is_reverse: true, started_at: '2026-04-01T10:00:00Z' }),
      ],
      count: 2,
    })

    const { unmount } = renderHarness({
      segment: { segment_type: 'standard', bidirectional: false, climb_type: 'bergauf' },
    })

    const forwardRadio = await screen.findByRole('radio', { name: 'Bergauf (1)' })
    const reverseRadio = screen.getByRole('radio', { name: 'Bergab (1)' })
    // On tie, forward (today's direction) is selected by default
    expect(forwardRadio).toHaveAttribute('aria-checked', 'true')
    expect(reverseRadio).toHaveAttribute('aria-checked', 'false')
    expect(screen.getByText('Fahrt 1')).toBeInTheDocument()
    expect(screen.queryByText('Fahrt 2')).not.toBeInTheDocument()

    // Keyboard navigation switches direction
    fireEvent.keyDown(forwardRadio.parentElement!, { key: 'ArrowRight' })
    expect(screen.getByRole('radio', { name: 'Bergab (1)' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByText('Fahrt 2')).toBeInTheDocument()
    expect(screen.queryByText('Fahrt 1')).not.toBeInTheDocument()
    unmount()

    // Lap course shows no direction selection even when rides have mixed is_reverse
    renderHarness({
      segment: { segment_type: 'lap', bidirectional: true },
    })
    expect(await screen.findByText('Fahrt 1')).toBeInTheDocument()
    expect(screen.getByText('Fahrt 2')).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup')).not.toBeInTheDocument()
  })

  it('breaks sport ties by most recent ride and keeps the selected sport when date filter hides it', async () => {
    fetchPerformancesMock.mockResolvedValue({
      performances: [
        // 2 cycling rides (older), 2 running rides (most recent -> wins tie!)
        perf({ id: 'c1', sport_type: 'cycling', started_at: '2025-05-01T10:00:00Z', title: 'Rad 1' }),
        perf({ id: 'c2', sport_type: 'cycling', started_at: '2025-05-02T10:00:00Z', title: 'Rad 2' }),
        perf({ id: 'r1', sport_type: 'running', started_at: '2026-05-01T10:00:00Z', title: 'Lauf 1' }),
        perf({ id: 'r2', sport_type: 'running', started_at: '2026-06-01T10:00:00Z', title: 'Lauf 2' }),
      ],
      count: 4,
    })

    const { rerender, queryClient } = renderHarness({
      segment: { segment_type: 'standard', climb_type: 'standard' },
    })

    // Running wins tie because 2026-06-01 is newest
    expect(await screen.findByRole('radio', { name: 'Laufen (2)' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('radio', { name: 'Radfahren (2)' })).toHaveAttribute('aria-checked', 'false')

    // User chooses Cycling, then applies a 2026 date filter that hides all Cycling rides
    fireEvent.click(screen.getByRole('radio', { name: 'Radfahren (2)' }))
    expect(screen.getByText('Rad 1')).toBeInTheDocument()

    rerender(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <Harness
            segment={{ segment_type: 'standard', climb_type: 'standard' }}
            dateFrom="2026-01-01"
            dateTo="2026-12-31"
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // Cycling stays selected with count (0); Running shows (2); empty-in-range message (not "no own rides")
    expect(screen.getByRole('radio', { name: 'Radfahren (0)' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('radio', { name: 'Laufen (2)' })).toHaveAttribute('aria-checked', 'false')
    expect(screen.getByText('Keine Fahrten im gewählten Zeitraum')).toBeInTheDocument()
    expect(screen.queryByText('Noch keine eigenen Fahrten')).not.toBeInTheDocument()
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

    const { queryClient } = renderHarness({ segment: { segment_type: 'standard' } })
    fireEvent.click(await screen.findByRole('radio', { name: 'Radfahren (1)' }))
    expect(screen.getByText('Rad 1')).toBeInTheDocument()

    await queryClient.invalidateQueries({ queryKey: ['segment-performances', 'seg-1'] })

    await waitFor(() => expect(screen.getByText('Lauf 1')).toBeInTheDocument())
    // Only the directions of the remaining sport are left, and they can still be chosen.
    expect(screen.queryByRole('radiogroup', { name: 'Sportart' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('radio', { name: 'Gegenrichtung (1)' }))
    expect(screen.getByText('Lauf 2')).toBeInTheDocument()
    expect(screen.queryByText('Lauf 1')).not.toBeInTheDocument()
  })

  it('starts with the more frequent direction', async () => {
    fetchPerformancesMock.mockResolvedValue({
      performances: [perf({ id: '1' }), perf({ id: '2', is_reverse: true }), perf({ id: '3', is_reverse: true })],
      count: 3,
    })
    renderHarness({ segment: { segment_type: 'standard' } })
    expect(await screen.findByRole('radio', { name: 'Gegenrichtung (2)' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.queryByText('Fahrt 1')).not.toBeInTheDocument()
  })

  it('keeps the chosen rides when the segment is reversed', async () => {
    const rides = [perf({ id: 'up1' }), perf({ id: 'up2' }), perf({ id: 'down', is_reverse: true })]
    fetchPerformancesMock
      .mockResolvedValueOnce({ performances: rides, count: 3 })
      .mockResolvedValueOnce({ performances: rides.map(r => ({ ...r, is_reverse: !r.is_reverse })), count: 3 })
    const { queryClient } = renderHarness({ segment: { segment_type: 'standard' } })
    fireEvent.click(await screen.findByRole('radio', { name: 'Gegenrichtung (1)' }))
    expect(screen.getByText('Fahrt down')).toBeInTheDocument()

    await queryClient.invalidateQueries({ queryKey: ['segment-performances', 'seg-1'] })

    expect(await screen.findByRole('radio', { name: 'Streckenrichtung (1)' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByText('Fahrt down')).toBeInTheDocument()
    expect(screen.queryByText('Fahrt up1')).not.toBeInTheDocument()
  })

  it('keeps the choice and the rides when loading them again fails', async () => {
    fetchPerformancesMock
      .mockResolvedValueOnce({ performances: [perf({ id: '1' }), perf({ id: '2', is_reverse: true })], count: 2 })
      .mockRejectedValueOnce(new Error('network error'))
    const { queryClient } = renderHarness({ segment: { segment_type: 'standard' } })
    await screen.findByText('Fahrt 1')

    await queryClient.invalidateQueries({ queryKey: ['segment-performances', 'seg-1'] })

    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.getByText('Fahrt 1')).toBeInTheDocument()
    expect(screen.getByRole('radiogroup', { name: 'Richtung' })).toBeInTheDocument()
  })

  it('groups by leaderboard_sport_type while displaying the activity own sport on each row', async () => {
    fetchPerformancesMock.mockResolvedValue({
      performances: [
        perf({
          id: '1',
          sport_type: 'cycling',
          sub_type: 'mountain',
          leaderboard_sport_type: 'cycling',
          title: 'MTB Tour',
        }),
        perf({
          id: '2',
          sport_type: 'running',
          sub_type: 'trail',
          leaderboard_sport_type: 'running',
          title: 'Berglauf',
        }),
      ],
      count: 2,
    })

    renderHarness({ segment: { segment_type: 'standard' } })
    expect(await screen.findByRole('radio', { name: 'Radfahren (1)' })).toBeInTheDocument()
    expect(screen.getByRole('radio', { name: 'Laufen (1)' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('radio', { name: 'Radfahren (1)' }))
    expect(screen.getByText('MTB Tour')).toBeInTheDocument()
    expect(screen.getByText('MTB')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('radio', { name: 'Laufen (1)' }))
    expect(screen.getByText('Berglauf')).toBeInTheDocument()
    expect(screen.getByText('Trail')).toBeInTheDocument()
  })

  it('distinguishes empty own rides from a load failure with retry', async () => {
    fetchPerformancesMock.mockResolvedValueOnce({ performances: [], count: 0 })
    const { unmount } = renderHarness({ segment: { segment_type: 'standard' } })
    expect(await screen.findByText('Noch keine eigenen Fahrten')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.queryByRole('radiogroup')).not.toBeInTheDocument()
    unmount()

    fetchPerformancesMock
      .mockRejectedValueOnce(new Error('network error'))
      .mockResolvedValueOnce({ performances: [perf({ id: '1', title: 'Wieder da' })], count: 1 })
    renderHarness({ segment: { segment_type: 'standard' } })

    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.queryByText('Noch keine eigenen Fahrten')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('Wieder da')).toBeInTheDocument()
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
    const year = { dateFrom: '2026-01-01', dateTo: '2026-12-31' }
    const cells = (title: string) =>
      [...screen.getByText(title).closest('tr')!.querySelectorAll('td')].slice(0, 3).map(cell => cell.textContent)

    it('takes ranks from the answer for the period', async () => {
      answers([ranked('last', 48, 1, 48), ranked('this', 52, 2, 48)], async () => ({
        performances: [ranked('this', 52, 1, 52)],
      }))
      renderHarness(year)
      await screen.findByText('Fahrt this')
      expect(fetchPerformancesMock).toHaveBeenCalledWith('seg-1', { from: '2026-01-01', to: '2026-12-31' })
      expect(cells('Fahrt this')).toEqual(['1', '0:52', ''])
      expect(screen.queryByText('Fahrt last')).toBeNull()
    })

    it('keeps the sport of all times when the period has none of it', async () => {
      const rides = Array.from({ length: 10 }, (_, i) => ranked(`bike${i}`, 50 + i, i + 1, 50))
      const run = ranked('run', 90, 1, 90, { sport_type: 'running' })
      answers([...rides, run], async () => ({ performances: [run] }))
      renderHarness(year)
      expect(await screen.findByRole('radio', { name: 'Radfahren (0)' })).toHaveAttribute('aria-checked', 'true')
      expect(screen.getByText('Keine Fahrten im gewählten Zeitraum')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('radio', { name: 'Laufen (1)' }))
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
      const { rerender, queryClient } = renderHarness()
      await screen.findByText('Fahrt last')
      expect(screen.getByTestId('outdated')).toHaveTextContent('false')
      rerender(
        <QueryClientProvider client={queryClient}>
          <MemoryRouter>
            <Harness {...year} />
          </MemoryRouter>
        </QueryClientProvider>,
      )
      expect(cells('Fahrt this')).toEqual(['2', '0:52', '+0:04'])
      expect(screen.getByTestId('outdated')).toHaveTextContent('true')
      settle.reject()
      await screen.findByRole('alert')
      expect(screen.getByTestId('outdated')).toHaveTextContent('true')
      expect(screen.getByText('Fahrt last')).toBeInTheDocument()

      fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
      await waitFor(() => expect(fetchPerformancesMock).toHaveBeenCalledTimes(4))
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

    it('stays on the same passes after a reversal that shows other copies', async () => {
      const start = (hour: number) => ({ traversal_started_at: `2026-05-10T${hour}:00:00Z` })
      const before = [
        ranked('up1', 50, 1, 50, start(10)),
        ranked('up2', 51, 2, 50, start(11)),
        ranked('down', 40, 1, 40, { ...start(12), activity_id: 'descent', is_reverse: true }),
      ]
      const after = before.map(ride => ({ ...ride, id: `copy-${ride.id}`, is_reverse: !ride.is_reverse }))
      fetchPerformancesMock
        .mockResolvedValueOnce({ performances: before })
        .mockResolvedValueOnce({ performances: after })
      const { queryClient } = renderHarness({ segment: { segment_type: 'standard' } })
      fireEvent.click(await screen.findByRole('radio', { name: 'Gegenrichtung (1)' }))
      await queryClient.invalidateQueries({ queryKey: ['segment-performances', 'seg-1'] })
      expect(await screen.findByRole('radio', { name: 'Streckenrichtung (1)' })).toHaveAttribute('aria-checked', 'true')
      expect(screen.getByText('Fahrt down')).toBeInTheDocument()
      expect(screen.queryByText('Fahrt up1')).toBeNull()
    })
  })
})
