import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { SegmentSection } from './SegmentSection'
import { fetchGlobalTopSegmentPRs } from '@/api/segments'
import type { GlobalTopSegmentEffort, SegmentEffort } from '@/api/segments'

vi.mock('@/api/segments', () => ({
  fetchGlobalTopSegmentPRs: vi.fn(),
}))

import '@/i18n/i18n'

function effort(id: string, elapsed: number, values: Partial<SegmentEffort> = {}): SegmentEffort {
  return {
    id,
    segment_id: `segment-${id}`,
    activity_id: `activity-${id}`,
    started_at: '2026-05-20T12:00:00Z',
    elapsed_time_s: elapsed,
    is_reverse: false,
    sport_type: 'cycling',
    leaderboard_sport_type: 'cycling',
    is_personal_best: values.personal_rank === 1,
    is_segment_record: false,
    segment_name: `Segment ${id}`,
    segment_type: 'standard',
    own_best_time_s: elapsed,
    course: { current: true },
    ...values,
  }
}

function place(id: string, elapsed: number, rank: number, people: number, values: Partial<SegmentEffort> = {}) {
  return {
    ...effort(id, elapsed, { rank_overall: rank, participant_count: people, ...values }),
    athlete_count: people,
  } as GlobalTopSegmentEffort
}

function show(personal: SegmentEffort[], effortFilter?: (effort: SegmentEffort) => boolean) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <SegmentSection personalPRs={personal} effortFilter={effortFilter} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const openTopPlaces = () => userEvent.click(screen.getByRole('button', { name: 'Global Top 10' }))
const rowOf = (name: string) => within(screen.getByText(name).closest('a')!)
const topPlaces = (efforts: GlobalTopSegmentEffort[]) =>
  vi.mocked(fetchGlobalTopSegmentPRs).mockResolvedValue({ efforts, count: efforts.length })

describe('segment section of the best times', () => {
  beforeEach(() => {
    vi.mocked(fetchGlobalTopSegmentPRs).mockReset()
  })

  it('is left out without an own time', () => {
    show([])
    expect(screen.queryByText('Segmente')).toBeNull()
  })

  it('lists the own times with rank, sport, direction and course of their ranking', () => {
    show([
      effort('a', 45, { personal_rank: 1 }),
      effort('b', 48, { personal_rank: 2, is_reverse: true, leaderboard_sport_type: 'running', sport_type: 'running' }),
      effort('c', 50, {
        personal_rank: 3,
        course: {
          current: false,
          periods: [{ from: null, until: '2026-12-01T00:00:00' }],
          version_starts: [null, '2026-12-01T00:00:00'],
        },
      }),
      effort('d', 52, { personal_rank: 1, course: { current: false } }),
    ])

    const first = rowOf('Segment a')
    expect(first.getByText('#1')).toBeInTheDocument()
    expect(first.getByText('Radfahren · Streckenrichtung')).toBeInTheDocument()
    expect(rowOf('Segment b').getByText('Laufen · Gegenrichtung')).toBeInTheDocument()
    expect(rowOf('Segment c').getByText('Radfahren · Streckenrichtung · bis 30.11.2026')).toBeInTheDocument()
    expect(rowOf('Segment d').getByText('Radfahren · Streckenrichtung · Frühere Strecke')).toBeInTheDocument()
    expect(fetchGlobalTopSegmentPRs).not.toHaveBeenCalled()
  })

  it('loads the top places when their tab is opened and names place and people of each ranking', async () => {
    topPlaces([place('a', 48, 1, 2), place('b', 50, 3, 14, { is_reverse: true })])
    show([effort('a', 45, { personal_rank: 1 })])
    expect(fetchGlobalTopSegmentPRs).not.toHaveBeenCalled()

    await openTopPlaces()

    expect(await screen.findByText('Platz 1 von 2 Personen')).toBeInTheDocument()
    const record = rowOf('Segment a')
    expect(record.getByText('Rekord')).toBeInTheDocument()
    expect(record.getByText('0:48')).toBeInTheDocument()
    const third = rowOf('Segment b')
    expect(third.getByText('Platz 3 von 14 Personen')).toBeInTheDocument()
    expect(third.getByText('Radfahren · Gegenrichtung')).toBeInTheDocument()
    expect(third.queryByText('Rekord')).toBeNull()
  })

  it('keeps the section and says so in the tab when nothing matches the sport filter', async () => {
    topPlaces([place('a', 48, 1, 2)])
    show([effort('a', 45, { personal_rank: 1 })], candidate => candidate.sport_type === 'running')

    expect(screen.getByText('Keine Segmentzeiten für diese Auswahl')).toBeInTheDocument()
    await openTopPlaces()
    await waitFor(() => expect(fetchGlobalTopSegmentPRs).toHaveBeenCalled())
    expect(await screen.findByText('Keine Segmentzeiten für diese Auswahl')).toBeInTheDocument()
    expect(screen.queryByText('Segment a')).toBeNull()
  })

  it('says that there is no place among the first ten yet', async () => {
    topPlaces([])
    show([effort('a', 45, { personal_rank: 1 })])
    await openTopPlaces()
    expect(await screen.findByText(/Noch kein Platz unter den ersten zehn/)).toBeInTheDocument()
  })

  it('names a failed request as an error and loads again on request', async () => {
    vi.mocked(fetchGlobalTopSegmentPRs).mockRejectedValueOnce(new Error('unavailable'))
    show([effort('a', 45, { personal_rank: 1 })])
    await openTopPlaces()

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Die Plätze konnten nicht geladen werden.')
    expect(screen.queryByText(/Noch kein Platz/)).toBeNull()

    topPlaces([place('a', 48, 2, 5)])
    await userEvent.click(within(alert).getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('Platz 2 von 5 Personen')).toBeInTheDocument()
  })

  it('shows neither ranks nor places of an older server', async () => {
    show([effort('a', 45, { personal_rank: 1, own_best_time_s: undefined, course: undefined })])

    const stored = rowOf('Segment a')
    expect(stored.getByText('0:45')).toBeInTheDocument()
    expect(stored.queryByText('#1')).toBeNull()

    await openTopPlaces()
    expect(screen.getByText('Der Vergleich mit anderen ist gerade nicht verfügbar.')).toBeInTheDocument()
    expect(fetchGlobalTopSegmentPRs).not.toHaveBeenCalled()
  })

  it('shows no place of a list without the number of people of each ranking', async () => {
    topPlaces([place('a', 48, 1, 2, { participant_count: undefined })])
    show([effort('a', 45, { personal_rank: 1 })])
    await openTopPlaces()

    expect(await screen.findByText('Der Vergleich mit anderen ist gerade nicht verfügbar.')).toBeInTheDocument()
    expect(screen.queryByText(/Platz|Rekord|#1/)).toBeNull()
  })
})
