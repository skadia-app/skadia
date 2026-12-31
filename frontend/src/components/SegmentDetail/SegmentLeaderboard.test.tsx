import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { LeaderboardEntry, SegmentLeaderboardQuery } from '@/api/segments'
import { useState } from 'react'
import { MAX_ROWS, type SegmentLeaderboardState, useSegmentLeaderboard } from '@/hooks/useSegmentLeaderboard'
import type { SegmentAnswersState } from '@/hooks/useSegmentPerformances'
import { i18n } from '@/i18n/i18n'
import { FASTEST_FIRST } from '@/lib/segmentSort'
import { SegmentLeaderboard } from './SegmentLeaderboard'

const { leaderboard } = vi.hoisted(() => ({ leaderboard: vi.fn() }))
vi.mock('@/api/segments', async original => ({
  ...(await original<object>()),
  fetchSegmentLeaderboard: leaderboard,
}))

const person = (place: number, values: object = {}) => ({
  id: `row-${place}`,
  user_id: `user-${place}`,
  display_name: `Person ${place}`,
  elapsed_time_s: 70 + place,
  rank_overall: place,
  participant_count: 3,
  started_at: '2026-12-05T22:00:00Z',
  local_date: '2026-12-06',
  ...values,
})
const people = (count: number, values: object = {}) =>
  Array.from({ length: count }, (_, i) => person(i + 1, { participant_count: count, ...values }))
const answered: SegmentAnswersState = {
  answers: {},
  isFetching: false,
  isError: false,
  timesFailed: false,
  versionsFailed: false,
  retry: vi.fn(),
}

function List({ query, loaded }: { query: SegmentLeaderboardQuery; loaded: SegmentAnswersState }) {
  const [sort, setSort] = useState(FASTEST_FIRST)
  const state = useSegmentLeaderboard({ segmentId: 'seg', viewerId: 'viewer', query, sort, enabled: true })
  return (
    <SegmentLeaderboard leaderboard={state} viewerId="viewer" loaded={loaded} onSort={setSort} empty={<p>Leer</p>} />
  )
}
function show(query: SegmentLeaderboardQuery = {}, loaded = answered) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <List query={{ sport_type: 'cycling', is_reverse: false, ...query }} loaded={loaded} />
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  leaderboard.mockReset().mockResolvedValue(people(3))
  await i18n.changeLanguage('de')
})

describe('SegmentLeaderboard', () => {
  it('shows the number of people, the day at the place of the ride and the own entry', async () => {
    leaderboard.mockResolvedValue([person(1), person(2, { user_id: 'viewer' }), person(3)])
    show()
    expect(await screen.findByText('3 Personen')).toBeInTheDocument()
    expect(screen.getAllByText('06.12.2026')).toHaveLength(3)
    expect(screen.getByText('Person 2').closest('tr')).toHaveAttribute('aria-current', 'true')
    expect(screen.getByText('Person 1').closest('tr')).not.toHaveAttribute('aria-current')
  })

  it('does not pass off the list of a server that ignores the period as the one asked for', async () => {
    leaderboard.mockResolvedValue(people(3, { participant_count: undefined }))
    show({ from: '2026-01-01' })
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.queryByText('Person 1')).toBeNull()
  })

  it('shows the list of an older server without the number of people', async () => {
    leaderboard.mockResolvedValue(people(2, { participant_count: undefined }))
    show()
    expect(await screen.findByText('Person 2')).toBeInTheDocument()
    expect(screen.queryByText(/Personen/)).toBeNull()
  })

  it('neither sorts nor lengthens the list of a server that cannot', async () => {
    leaderboard.mockResolvedValue([...people(100, { participant_count: 250 }), person(180, { user_id: 'viewer' })])
    show()
    expect((await screen.findByText('Person 180')).closest('tr')).toHaveClass('border-double')
    expect(screen.queryByRole('button')).toBeNull()
    expect(screen.queryByRole('columnheader', { name: 'Abstand' })).toBeNull()
  })

  it('does not set the own entry apart where only this one was missing', async () => {
    const last = person(101, { user_id: 'viewer', participant_count: 101, best_time_s: 71 })
    leaderboard.mockResolvedValue([...people(100, { participant_count: 101, best_time_s: 71 }), last])
    show()
    expect((await screen.findByText('Person 101')).closest('tr')).not.toHaveClass('border-double')
    expect(screen.queryByRole('button', { name: /weitere/ })).toBeNull()
  })

  it('says at the longest list what shows the rest', () => {
    const state: SegmentLeaderboardState = {
      rows: people(2, { participant_count: 1200, best_time_s: 71 }) as LeaderboardEntry[],
      listed: MAX_ROWS,
      sort: FASTEST_FIRST,
      sortable: true,
      people: 1200,
      remaining: 0,
      showMore: vi.fn(),
      isOutdated: false,
      isLoading: false,
      isFetching: false,
      isError: false,
      ignoresFilters: false,
      retry: vi.fn(),
    }
    render(<SegmentLeaderboard leaderboard={state} loaded={answered} onSort={vi.fn()} empty={null} />)
    expect(screen.getByText(/höchstens 1000 Personen.*umgekehrte Sortierung/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /weitere/ })).toBeNull()
  })

  it('keeps the rows in their order when another order cannot be loaded', async () => {
    leaderboard.mockResolvedValueOnce(people(3, { best_time_s: 71 })).mockRejectedValueOnce(new Error('offline'))
    show()
    const date = await screen.findByRole('button', { name: 'Datum' })
    fireEvent.click(date)
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.getByText('Person 1')).toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: 'Zeit' })).toHaveAttribute('aria-sort', 'ascending')
    leaderboard.mockResolvedValue(people(3, { best_time_s: 71 }).reverse())
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() =>
      expect(screen.getByRole('columnheader', { name: 'Datum' })).toHaveAttribute('aria-sort', 'descending'),
    )
  })

  it('does not call the list empty without knowing what there are times for', async () => {
    leaderboard.mockResolvedValue([])
    const retry = vi.fn()
    show({}, { ...answered, versionsFailed: true, retry })
    const again = await screen.findByRole('button', { name: 'Erneut versuchen' })
    await waitFor(() => expect(again).toBeEnabled())
    fireEvent.click(again)
    expect(retry).toHaveBeenCalled()
    expect(screen.queryByText('Leer')).toBeNull()
  })
})
