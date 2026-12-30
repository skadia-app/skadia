import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Segment, SegmentVersions } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import { LeaderboardModal } from './LeaderboardModal'

const { leaderboard, versions } = vi.hoisted(() => ({ leaderboard: vi.fn(), versions: vi.fn() }))
vi.mock('@/api/segments', async original => ({
  ...(await original<object>()),
  fetchSegmentLeaderboard: leaderboard,
  fetchSegmentVersions: versions,
}))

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
function show(course = segment, signedIn = true, ownRun = false, onClose = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <LeaderboardModal segment={course} viewerId={signedIn ? 'viewer' : undefined} ownRun={ownRun} onClose={onClose} />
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
    fireEvent.change(screen.getByRole('combobox', { name: 'Strecke' }), { target: { value: 'old' } })
    await waitFor(() =>
      expect(leaderboard).toHaveBeenLastCalledWith(segment.id, {
        ...common,
        scope: 'equivalence_group',
        leaderboard_equivalence_group_id: 'old',
      }),
    )
    fireEvent.change(screen.getByRole('combobox', { name: 'Strecke' }), { target: { value: 'all' } })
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
  it('offers no reverse direction or course selector for a single checkpoint course', async () => {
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
  it('links to the course with times and switches direction', async () => {
    versions.mockResolvedValue({
      ...data,
      sports: [
        { ...sport, groups: [{ ...group, leaderboard_group_id: 'old', public: { forward: false, reverse: true } }] },
      ],
    })
    show()
    expect(await screen.findByText('Auf dieser Strecke noch keine Zeiten')).toBeInTheDocument()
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
      'Auf dieser Strecke noch keine Zeiten',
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

const allKinds = { sub_types: ['generic', 'gravel_cycling', 'road'], electric: true, non_electric: true }
const filterGroup = {
  ...group,
  filters: { public: { forward: allKinds, reverse: allKinds }, own: { forward: allKinds, reverse: allKinds } },
}
const filterSport = { ...sport, sub_types: ['road', 'gravel_cycling', 'generic'], groups: [filterGroup] }
const filterData: SegmentVersions = { ...data, sports: [filterSport] }
const ranked = {
  ...entry,
  user_id: 'user-2',
  rank_overall: 1,
  participant_count: 3,
  local_date: '2026-12-06',
}
const select = (name: string) => screen.getByRole('combobox', { name })
const choose = (name: string, value: string) => fireEvent.change(select(name), { target: { value } })
const filterFields = () =>
  ['Unterart', 'E-Bike'].filter(name => screen.queryByRole('combobox', { name })).length +
  (screen.queryByRole('group', { name: 'Zeitraum' }) ? 1 : 0)

describe('LeaderboardModal with filters', () => {
  beforeEach(() => {
    versions.mockReset().mockResolvedValue(filterData)
    leaderboard.mockReset().mockResolvedValue([ranked])
  })
  it('shows the number of people and the day at the place of the ride', async () => {
    show()
    expect(await screen.findByText('3 Personen')).toBeInTheDocument()
    expect(screen.getByText(/06\.12\./)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Nur ich' }))
    await waitFor(() => expect(leaderboard).toHaveBeenCalledTimes(2))
    await screen.findByText('Taylor')
    expect(screen.queryByText('3 Personen')).not.toBeInTheDocument()
  })
  it('marks the own entry and sets it apart only after the first hundred', async () => {
    const people = Array.from({ length: 100 }, (_, i) => ({
      ...ranked,
      id: `row-${i}`,
      user_id: `user-${i}`,
      display_name: `Person ${i}`,
      rank_overall: i + 1,
    }))
    const own = { ...ranked, id: 'own', user_id: 'viewer', display_name: 'Viewer', rank_overall: 101 }
    leaderboard.mockResolvedValue([...people, own])
    const client = show()
    const last = (await screen.findByText('Viewer')).closest('tr')
    expect(last).toHaveAttribute('aria-current', 'true')
    expect(last).toHaveTextContent('#101')
    expect(last).toHaveClass('border-double')
    expect(screen.getByText('Person 99').closest('tr')).not.toHaveAttribute('aria-current')
    leaderboard.mockResolvedValue([people[0], { ...own, rank_overall: 2 }])
    await act(() => client.invalidateQueries({ queryKey: ['segment-leaderboard'] }))
    await waitFor(() => expect(screen.getByText('#2')).toBeInTheDocument())
    expect(screen.getByText('Viewer').closest('tr')).toHaveAttribute('aria-current', 'true')
    expect(screen.getByText('Viewer').closest('tr')).not.toHaveClass('border-double')
  })
  it('keeps the filters between everyone and the viewer', async () => {
    show()
    await screen.findByText('Taylor')
    choose('Unterart', 'generic')
    choose('E-Bike', 'exclude_electric')
    fireEvent.click(within(screen.getByRole('group', { name: 'Zeitraum' })).getByRole('button'))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('dateRangePicker.shortcuts.last30Days') }))
    const filters = {
      sub_type: 'generic',
      electric_mode: 'exclude_electric',
      from: expect.stringMatching(/^\d{4}-\d\d-\d\d$/),
      to: expect.stringMatching(/^\d{4}-\d\d-\d\d$/),
    }
    for (const [name, mine] of [
      ['Nur ich', true],
      ['Alle', false],
    ] as const) {
      fireEvent.click(screen.getByRole('button', { name }))
      await waitFor(() =>
        expect(leaderboard).toHaveBeenLastCalledWith(
          segment.id,
          expect.objectContaining({ ...filters, only_mine: mine }),
        ),
      )
      expect(select('Unterart')).toHaveValue('generic')
      expect(select('E-Bike')).toHaveValue('exclude_electric')
    }
  })
  it('shows the subtypes in the order of the server', async () => {
    show()
    await screen.findByText('Taylor')
    const labels = within(select('Unterart'))
      .getAllByRole('option')
      .map(option => option.textContent)
    expect(labels).toEqual(['Alle', 'Rennrad', 'Gravel', 'Ohne Angabe'])
  })
  it('closes only the calendar with Escape and beside it', async () => {
    const onClose = vi.fn()
    show(segment, true, false, onClose)
    await screen.findByText('Taylor')
    choose('E-Bike', 'exclude_electric')
    const period = within(screen.getByRole('group', { name: 'Zeitraum' })).getByRole('button')
    fireEvent.click(period)
    fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Escape' })
    expect(screen.queryAllByRole('grid')).toHaveLength(0)
    expect(period).toHaveFocus()
    expect(onClose).not.toHaveBeenCalled()
    expect(select('E-Bike')).toHaveValue('exclude_electric')
    fireEvent.keyDown(period, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
  })
  it('explains that no time matches the filters and resets them', async () => {
    leaderboard.mockImplementation(async (_, query) => (query.electric_mode ? [] : [ranked]))
    show()
    await screen.findByText('Taylor')
    choose('E-Bike', 'only_electric')
    expect(await screen.findByText('Keine Zeit passt zu diesen Filtern.')).toBeInTheDocument()
    expect(filterFields()).toBe(3)
    expect(select('E-Bike')).toHaveValue('only_electric')
    fireEvent.click(screen.getByRole('button', { name: 'Filter zurücksetzen' }))
    expect(await screen.findByText('Taylor')).toBeInTheDocument()
    expect(select('E-Bike')).toHaveValue('')
  })
  it('drops the e-bike filter for a sport without e-bikes', async () => {
    const foot = { sub_types: ['trail'], electric: false, non_electric: true }
    const running = {
      sport_type: 'running',
      groups: [{ ...group, filters: { public: { forward: foot, reverse: foot } } }],
    }
    versions.mockResolvedValue({ ...filterData, sports: [filterSport, running] })
    show()
    await screen.findByText('Taylor')
    choose('E-Bike', 'only_electric')
    choose('Sportart', 'running')
    await waitFor(() =>
      expect(leaderboard).toHaveBeenLastCalledWith(segment.id, expect.objectContaining({ sport_type: 'running' })),
    )
    expect(leaderboard.mock.lastCall?.[1]).not.toHaveProperty('electric_mode')
    expect(filterFields()).toBe(1)
    choose('Sportart', 'cycling')
    expect(select('E-Bike')).toHaveValue('')
  })
  it('keeps the hint about private times free of filters', async () => {
    versions.mockResolvedValue({
      ...data,
      sports: [
        {
          ...sport,
          groups: [
            {
              ...group,
              public: { forward: false, reverse: false },
              filters: { public: {}, own: { reverse: { ...allKinds, sub_types: ['road'], electric: false } } },
            },
          ],
        },
      ],
    })
    show()
    expect(await screen.findByText('Deine Zeiten sind nur unter „Nur ich“ sichtbar.')).toBeInTheDocument()
    expect(filterFields()).toBe(0)
  })
  it.each([
    ['choices', data, ranked],
    ['list', filterData, { ...ranked, participant_count: undefined }],
  ])('shows neither filters nor a count when an older server returns the %s', async (_, offer, row) => {
    versions.mockResolvedValue(offer)
    leaderboard.mockResolvedValue([row])
    show()
    await screen.findByText('Taylor')
    expect(filterFields()).toBe(0)
    expect(screen.queryByText(/Person/)).not.toBeInTheDocument()
  })
  it('gives up the filters when an older server answers the filtered list', async () => {
    leaderboard.mockImplementation(async (_, query) => [
      query.electric_mode ? { ...ranked, participant_count: undefined } : ranked,
    ])
    show()
    await screen.findByText('3 Personen')
    choose('E-Bike', 'exclude_electric')
    await waitFor(() => expect(leaderboard).toHaveBeenCalledTimes(2))
    expect(await screen.findByText('3 Personen')).toBeInTheDocument()
    expect(select('E-Bike')).toHaveValue('')
  })
  it('keeps the filters when the list is empty', async () => {
    leaderboard.mockResolvedValue([])
    show()
    expect(await screen.findByText('Auf dieser Strecke noch keine Zeiten')).toBeInTheDocument()
    expect(filterFields()).toBe(3)
  })
})
