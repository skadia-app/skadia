import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Segment, SegmentVersions } from '@/api/segments'
import { LeaderboardModal } from './LeaderboardModal'

const { leaderboard, versions } = vi.hoisted(() => ({ leaderboard: vi.fn(), versions: vi.fn() }))
vi.mock('@/api/segments', () => ({ fetchSegmentLeaderboard: leaderboard, fetchSegmentVersions: versions }))

const segment: Segment = {
  id: 'seg-versioned',
  name: 'Versioniertes Segment',
  sport_group: 'bike',
  segment_type: 'trail',
  segment_type_meta: {},
  effort_count: 1,
  athlete_count: 1,
  ridden_count: 1,
  is_favorite: false,
  visibility: 'public',
  created_by: 'user-1',
  created_at: '2026-05-07T00:00:00Z',
  bidirectional: true,
  climb_type: 'bergauf',
}
const current = {
  id: 'v2',
  position: 2,
  leaderboard_group_id: 'new',
  valid_from_at: '2026-12-01T00:00:00',
  valid_until_at: null,
  is_current: true,
}
const old = {
  id: 'v1',
  position: 1,
  leaderboard_group_id: 'old',
  valid_from_at: null,
  valid_until_at: current.valid_from_at,
  is_current: false,
}
const group = { leaderboard_group_id: 'new', public: { forward: true, reverse: true }, own: { forward: 1, reverse: 2 } }
const sport = { sport_type: 'cycling', groups: [group] }
const data: SegmentVersions = { reference_version_id: 'v2', versions: [old, current], sports: [sport] }
const entry = {
  id: 'row',
  display_name: 'Taylor',
  gear_name: 'Road bike',
  elapsed_time_s: 72,
  started_at: '2026-12-05T10:00:00Z',
}
function show(course = segment, signedIn = true, ownRun = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <LeaderboardModal segment={course} viewerId={signedIn ? 'viewer' : undefined} ownRun={ownRun} onClose={vi.fn()} />
    </QueryClientProvider>,
  )
  return client
}

describe('LeaderboardModal', () => {
  beforeEach(() => {
    versions.mockReset().mockResolvedValue(data)
    leaderboard.mockReset().mockResolvedValue([entry])
  })
  it('requests the selected group or all versions with sport and direction', async () => {
    versions.mockResolvedValue({
      ...data,
      sports: [
        { ...sport, groups: [group, { ...group, leaderboard_group_id: 'old' }] },
        { ...sport, sport_type: 'running' },
      ],
    })
    show()
    await screen.findByText('Taylor')
    const common = { sport_type: 'cycling', only_mine: false, is_reverse: true }
    expect(leaderboard).toHaveBeenLastCalledWith(segment.id, {
      ...common,
      scope: 'equivalence_group',
      leaderboard_equivalence_group_id: 'new',
    })
    fireEvent.change(screen.getByRole('combobox', { name: 'Zeitraum' }), { target: { value: 'old' } })
    await waitFor(() =>
      expect(leaderboard).toHaveBeenLastCalledWith(segment.id, {
        ...common,
        scope: 'equivalence_group',
        leaderboard_equivalence_group_id: 'old',
      }),
    )
    fireEvent.change(screen.getByRole('combobox', { name: 'Zeitraum' }), { target: { value: 'all' } })
    expect(
      screen.getByText('Zeiten auf verschiedenen Versionen der Strecke sind nur bedingt vergleichbar.'),
    ).toBeInTheDocument()
    await waitFor(() => expect(leaderboard).toHaveBeenLastCalledWith(segment.id, { ...common, scope: 'sport_overall' }))
    fireEvent.change(screen.getByRole('combobox', { name: 'Sportart' }), { target: { value: 'running' } })
    fireEvent.change(screen.getByRole('combobox', { name: 'Richtung' }), { target: { value: 'forward' } })
    fireEvent.click(screen.getByRole('button', { name: 'Nur ich' }))
    await waitFor(() =>
      expect(leaderboard).toHaveBeenLastCalledWith(segment.id, {
        sport_type: 'running',
        scope: 'sport_overall',
        only_mine: true,
        is_reverse: false,
      }),
    )
  })
  it('offers no reverse direction or period selector for a single checkpoint course', async () => {
    versions.mockResolvedValue({
      ...data,
      versions: [current],
      sports: [{ ...sport, groups: [{ ...group, public: { forward: true, reverse: false } }] }],
    })
    show({ ...segment, course_kind: 'checkpoint_sequence', bidirectional: false }, false)
    await screen.findByText('Taylor')
    expect(screen.getByText('Radfahren')).toBeInTheDocument()
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Nur ich' })).not.toBeInTheDocument()
    expect(leaderboard).toHaveBeenCalledWith(
      segment.id,
      expect.objectContaining({
        is_reverse: false,
        scope: 'equivalence_group',
        leaderboard_equivalence_group_id: 'new',
      }),
    )
  })
  it('links to unranked private rides without querying a nonexistent public direction', async () => {
    versions.mockResolvedValue({
      ...data,
      sports: [{ ...sport, groups: [{ ...group, public: { forward: false, reverse: false } }] }],
    })
    show()
    const mine = await screen.findByRole('button', { name: 'Zu „Nur ich“' })
    expect(leaderboard).not.toHaveBeenCalled()
    fireEvent.click(mine)
    expect(await screen.findByText('–')).toBeInTheDocument()
    expect(leaderboard).toHaveBeenCalledWith(segment.id, expect.objectContaining({ is_reverse: true, only_mine: true }))
  })
  it('links to the period with times and switches direction', async () => {
    versions.mockResolvedValue({
      ...data,
      sports: [
        { ...sport, groups: [{ ...group, leaderboard_group_id: 'old', public: { forward: false, reverse: true } }] },
      ],
    })
    show()
    expect(await screen.findByText('In diesem Zeitraum noch keine Zeiten')).toBeInTheDocument()
    expect(leaderboard).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'bis 30.11.2026' }))
    await screen.findByText('Taylor')
    expect(leaderboard).toHaveBeenCalledWith(
      segment.id,
      expect.objectContaining({ leaderboard_equivalence_group_id: 'old', is_reverse: true }),
    )
  })
  it('waits for the versions, then distinguishes both failures from empty results and retries', async () => {
    let reject!: (error: Error) => void
    versions.mockReturnValueOnce(
      new Promise((_, fail) => {
        reject = fail
      }),
    )
    leaderboard.mockRejectedValueOnce(new Error('unavailable'))
    show()
    expect(screen.getByRole('status')).toHaveTextContent('Lade Bestenliste')
    expect(leaderboard).not.toHaveBeenCalled()
    reject(new Error('unavailable'))
    await screen.findByRole('alert')
    expect(leaderboard).not.toHaveBeenCalled()
    fireEvent.click(screen.getByText('Erneut versuchen'))
    await waitFor(() => expect(leaderboard).toHaveBeenCalledTimes(1))
    await screen.findByRole('alert')
    expect(screen.queryByText('Noch keine Einträge')).not.toBeInTheDocument()
    fireEvent.click(screen.getByText('Erneut versuchen'))
    expect(await screen.findByText('Taylor')).toBeInTheDocument()
  })
  it('ignores a late answer to an earlier choice', async () => {
    let late!: (rows: unknown[]) => void
    leaderboard
      .mockReturnValueOnce(
        new Promise(resolve => {
          late = resolve
        }),
      )
      .mockResolvedValueOnce([{ ...entry, display_name: 'Robin' }])
    show()
    fireEvent.change(await screen.findByRole('combobox', { name: 'Richtung' }), { target: { value: 'forward' } })
    await screen.findByText('Robin')
    await act(async () => late([entry]))
    expect(screen.getByText('Robin')).toBeInTheDocument()
    expect(screen.queryByText('Taylor')).not.toBeInTheDocument()
  })
  it.each([
    ['segment', 'Noch keine Einträge', []],
    [
      'period',
      'In diesem Zeitraum noch keine Zeiten',
      [{ ...sport, groups: [{ ...group, leaderboard_group_id: 'old' }] }],
    ],
  ])('does not call a %s empty when refreshing the versions fails', async (_, empty, sports) => {
    versions.mockResolvedValueOnce({ ...data, sports })
    const client = show()
    await screen.findByText(empty)
    versions.mockRejectedValueOnce(new Error('unavailable'))
    await act(() => client.invalidateQueries({ queryKey: ['segment-versions'] }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.queryByText(empty)).not.toBeInTheDocument()
  })
  it('keeps the last table during refresh and falls back when a direction disappears', async () => {
    const client = show(segment, true, true)
    await screen.findByText('Taylor')
    expect(screen.getByText('Zeiten werden gerade neu ausgewertet')).toBeInTheDocument()
    let finish!: (result: SegmentVersions) => void
    versions.mockReturnValueOnce(
      new Promise(resolve => {
        finish = resolve
      }),
    )
    void client.invalidateQueries({ queryKey: ['segment-versions'] })
    expect(screen.getByText('Taylor')).toBeInTheDocument()
    finish({ ...data, sports: [{ ...sport, groups: [{ ...group, public: { forward: true, reverse: false } }] }] })
    await waitFor(() =>
      expect(leaderboard).toHaveBeenLastCalledWith(segment.id, expect.objectContaining({ is_reverse: false })),
    )
  })
})
