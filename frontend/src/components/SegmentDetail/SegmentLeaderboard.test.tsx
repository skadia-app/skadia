import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { SegmentLeaderboardQuery } from '@/api/segments'
import { useSegmentLeaderboard } from '@/hooks/useSegmentLeaderboard'
import type { SegmentAnswersState } from '@/hooks/useSegmentPerformances'
import { i18n } from '@/i18n/i18n'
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
  versionsFailed: false,
  retry: vi.fn(),
}

function List({ query, loaded }: { query: SegmentLeaderboardQuery; loaded: SegmentAnswersState }) {
  const state = useSegmentLeaderboard({ segmentId: 'seg', viewerId: 'viewer', query, enabled: true })
  return <SegmentLeaderboard leaderboard={state} viewerId="viewer" loaded={loaded} empty={<p>Leer</p>} />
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
