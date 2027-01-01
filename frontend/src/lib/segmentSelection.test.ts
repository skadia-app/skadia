import { describe, expect, it } from 'vitest'
import { NO_GEAR, type SegmentLeaderboardSport, type SegmentVersions } from '@/api/segments'
import { ALL_VERSIONS } from './segmentLeaderboard'
import {
  addressAfter,
  anchoredDirection,
  anchorRide,
  leaderboardEmptyReason,
  leaderboardQuery,
  NO_FILTERS,
  ownTimesEmptyReason,
  performancesQuery,
  readWishes,
  resolveSelection,
  type OwnTime,
  type SelectionSources,
  type SelectionWishes,
} from './segmentSelection'

const TODAY = '2026-08-14'

let ids = 0
function time(overrides: Partial<OwnTime> = {}): OwnTime {
  ids += 1
  return {
    id: `time-${ids}`,
    activity_id: `ride-${ids}`,
    started_at: '2026-05-10T10:00:00Z',
    traversal_started_at: '2026-05-10T10:20:00Z',
    sport_type: 'cycling',
    leaderboard_sport_type: 'cycling',
    sub_type: 'road',
    is_electric: false,
    is_reverse: false,
    ...overrides,
  }
}
const times = (count: number, overrides: Partial<OwnTime> = {}) => Array.from({ length: count }, () => time(overrides))

type Choices = { sub_types: string[]; electric: boolean; non_electric: boolean }
const choices = (sub_types = ['road'], electric = false): Choices => ({ sub_types, electric, non_electric: true })

function sport(
  name: string,
  forward: Choices | undefined,
  reverse?: Choices,
  group = 'now',
  own = { forward: 0, reverse: 0 },
): SegmentLeaderboardSport {
  return {
    sport_type: name,
    sub_types: ['mountain', 'gravel', 'road', 'generic'],
    groups: [
      {
        leaderboard_group_id: group,
        public: { forward: !!forward, reverse: !!reverse },
        own,
        filters: { public: { forward, reverse }, own: {} },
      },
    ],
  }
}

function versions(...sports: SegmentLeaderboardSport[]): SegmentVersions {
  const change = '2026-04-01T00:00:00Z'
  const version = (id: string, from: string | null, until: string | null) => ({
    id: `version-${id}`,
    leaderboard_group_id: id,
    valid_from_at: from,
    valid_until_at: until,
    is_current: !until,
    position: 1,
  })
  return {
    versions: [version('before', null, change), version('now', change, null)],
    reference_version_id: 'version-now',
    sports,
  }
}

function sources(own: OwnTime[] | undefined, offer: SegmentVersions | undefined, rest: Partial<SelectionSources> = {}) {
  return {
    segment: { segment_type: 'standard', visibility: 'public' },
    signedIn: true,
    own,
    versions: offer,
    filterable: true,
    ...rest,
  } as SelectionSources
}
const resolve = (from: SelectionSources, wishes: SelectionWishes = {}, today = TODAY) =>
  resolveSelection(from, wishes, today)
const open = (from: SelectionSources, address: string, today = TODAY) =>
  resolve(from, readWishes(new URLSearchParams(address)), today)
const choose = (from: SelectionSources, address: string, change: SelectionWishes) => {
  const params = new URLSearchParams(address)
  return addressAfter(params, from, readWishes(params), change, TODAY).toString()
}

describe('preselection', () => {
  it('takes the most frequent own sport and direction, whatever is public', () => {
    const from = sources(
      [...times(2, { leaderboard_sport_type: 'running' }), ...times(2), ...times(3, { is_reverse: true })],
      versions(sport('running', choices()), sport('cycling', choices())),
    )
    const { selection, offer } = resolve(from)
    expect(selection).toMatchObject({ tab: 'mine', sport: 'cycling', direction: 'reverse', course: 'now' })
    expect(offer.sports).toEqual(['cycling', 'running'])
    expect(offer.directions).toEqual(['forward', 'reverse'])
  })

  it('takes the first public sport without own times, against the course only if there is nothing else', () => {
    const offer = versions(sport('running', undefined, choices()), sport('cycling', choices(), choices()))
    expect(resolve(sources([], offer)).selection).toMatchObject({
      tab: 'leaderboard',
      sport: 'running',
      direction: 'reverse',
    })
    expect(resolve(sources([], offer), { sport: 'cycling' }).selection.direction).toBe('forward')
  })

  it('takes the sport ridden last if two were ridden equally often, and the course direction', () => {
    const own = [
      time({ started_at: '2026-01-10T10:00:00Z' }),
      time({ leaderboard_sport_type: 'running', is_reverse: true }),
      time({ started_at: '2026-01-11T10:00:00Z' }),
      time({ leaderboard_sport_type: 'running' }),
    ]
    expect(resolve(sources(own, versions())).selection).toMatchObject({ sport: 'running', direction: 'forward' })
  })

  it('reaches times without a listed course through all versions', () => {
    const offer = versions(sport('cycling', choices(), undefined, 'lost'))
    offer.versions = [{ ...offer.versions[1], leaderboard_group_id: '' }]
    expect(leaderboardQuery(resolve(sources([], offer)))?.scope).toBe('sport_overall')
  })

  it('keeps the last valid course when none is valid today', () => {
    const offer = versions(sport('cycling', choices(), undefined, 'before'))
    offer.versions[1] = { ...offer.versions[1], is_current: false, valid_until_at: '2026-06-01T00:00:00Z' }
    const { selection, offer: offered } = resolve(sources([], offer))
    expect(selection.course).toBe('now')
    expect(offered.courses.map(c => c.id)).toEqual(['now', 'before', ALL_VERSIONS])
  })

  it('has nothing to select where nobody has a time', () => {
    const from = sources([], versions())
    const resolved = resolve(from)
    expect(resolved.selection.sport).toBeUndefined()
    expect(leaderboardQuery(resolved)).toBeUndefined()
    expect(ownTimesEmptyReason(from, resolved)).toEqual({ kind: 'none' })
    expect(leaderboardEmptyReason(from, resolved)).toEqual({ kind: 'none' })
  })
})

describe('offer', () => {
  it('joins the public times of the course with the own times', () => {
    const cycling = sport('cycling', choices(['road'], true))
    cycling.groups.push(sport('cycling', choices(['gravel']), undefined, 'before').groups[0])
    const own = [time({ sub_type: 'mountain', gear_id: 'b', gear_name: 'Blue' }), time({ sub_type: null })]
    const { offer } = resolve(sources(own, versions(cycling)))
    expect(offer.subTypes).toEqual(['mountain', 'road', 'generic'])
    expect(offer.electric).toBe(true)
    expect(offer.gears).toEqual([
      { id: 'b', name: 'Blue' },
      { id: NO_GEAR, name: '' },
    ])
    expect(resolve(sources(own, versions(cycling)), { course: ALL_VERSIONS }).offer.subTypes).toContain('gravel')
    // Nobody else learns about the subtype of a private time.
    expect(resolve(sources([], versions(cycling))).offer).toMatchObject({ subTypes: [], gears: [] })
  })

  it('counts what every copy of a pass has', () => {
    const own = [
      time({
        gear_id: 'b',
        gear_name: 'Blue',
        other_copies: [{ sub_type: 'gravel', is_electric: true, gear_id: 'a', gear_name: 'Amber' }],
      }),
    ]
    const { offer } = resolve(sources(own, versions()))
    expect(offer).toMatchObject({ subTypes: ['gravel', 'road'], electric: true })
    expect(offer.gears.map(g => g.id)).toEqual(['a', 'b'])
  })

  it('depends on sport and direction, but not on tab, period and other filters', () => {
    const own = [
      ...times(3, { gear_id: 'b', gear_name: 'Blue' }),
      time({ sub_type: 'gravel', gear_id: 'a', gear_name: 'Amber' }),
      time({ is_reverse: true, sub_type: 'mountain', gear_id: 'c', gear_name: 'Coral' }),
    ]
    const from = sources(own, versions(sport('cycling', choices())))
    const { offer } = resolve(from)
    expect(offer.gears.map(g => g.id)).toEqual(['a', 'b'])
    const filtered = { tab: 'leaderboard', period: 'today', subType: 'gravel', gear: 'a' } as const
    expect(resolve(from, filtered).offer).toEqual(offer)
    expect(resolve(from, { direction: 'reverse' }).offer.gears).toEqual([])
  })

  it('makes a sport with unranked own times selectable', () => {
    const from = sources(
      [...times(2), time({ leaderboard_sport_type: 'running' })],
      versions(sport('cycling', choices())),
    )
    const resolved = resolve(from, { sport: 'running', tab: 'leaderboard' })
    expect(resolved.selection.sport).toBe('running')
    expect(leaderboardEmptyReason(from, resolved)).toMatchObject({ kind: 'elsewhere', ownTimes: true })
  })

  it('has no direction on a lap or checkpoint course and asks for the course direction', () => {
    for (const segment of [
      { segment_type: 'lap', visibility: 'public' },
      { segment_type: 'standard', course_kind: 'checkpoint_sequence', visibility: 'public' },
    ] as SelectionSources['segment'][]) {
      const from = sources(times(2, { is_reverse: true }), versions(sport('cycling', choices())), { segment })
      const resolved = open(from, 'direction=reverse')
      expect(resolved.offer.directions).toEqual([])
      expect(leaderboardQuery(resolved)).toMatchObject({ sport_type: 'cycling', is_reverse: false })
      expect(choose(from, '', { period: 'today' })).not.toContain('direction')
    }
  })

  it('offers neither leaderboard nor course on a lift from map data', () => {
    const own = [time(), time({ sub_type: 'gravel' })]
    const segment = { segment_type: 'lift', osm_lift_id: 7, visibility: 'public' } as SelectionSources['segment']
    const resolved = open(
      sources(own, versions(sport('cycling', choices(['mountain']))), { segment }),
      'tab=leaderboard',
    )
    expect(resolved.selection.tab).toBe('mine')
    expect(resolved.offer).toMatchObject({ tabs: ['mine'], courses: [], subTypes: ['gravel', 'road'], electric: false })
    expect(performancesQuery(resolved)).toEqual({})
  })

  it('drops the four fields when a server ignores them, but keeps the period', () => {
    const own = [time({ gear_id: 'a', gear_name: 'Amber' }), time({ sub_type: 'gravel', is_electric: true })]
    const from = sources(own, versions(sport('cycling', choices(['road', 'gravel'], true))), { filterable: false })
    const resolved = open(from, 'subtype=gravel&electric=only_electric&gear=a&course=before&period=today')
    expect(resolved.offer).toMatchObject({ subTypes: [], electric: false, gears: [], courses: [] })
    expect(resolved.filterCount).toBe(0)
    expect(performancesQuery(resolved)).toEqual({ from: TODAY, to: TODAY })
  })
})

describe('period', () => {
  const from = sources(times(1), versions(sport('cycling', choices())))

  it('turns words into the days that are current when the page is open', () => {
    expect(open(from, 'period=today').days).toEqual({ from: TODAY, to: TODAY })
    expect(open(from, 'period=today', '2026-08-15').days).toEqual({ from: '2026-08-15', to: '2026-08-15' })
    expect(open(from, 'period=yesterday', '2026-03-01').days).toEqual({ from: '2026-02-28', to: '2026-02-28' })
    expect(open(from, 'period=thisMonth').days).toEqual({ from: '2026-08-01', to: '2026-08-31' })
    expect(open(from, 'period=thisYear').days).toEqual({ from: '2026-01-01', to: '2026-12-31' })
  })

  it('keeps the days from the calendar', () => {
    const address = choose(from, 'period=today', { period: { from: '2026-01-01', to: '2026-12-31' } })
    expect(address).not.toContain('period')
    expect(open(from, address, '2027-02-02').days).toEqual({ from: '2026-01-01', to: '2026-12-31' })
    expect(choose(from, address, { period: undefined })).toBe('tab=mine&sport=cycling&direction=forward')
  })

  it('ignores days that do not exist or end before they begin', () => {
    for (const address of ['from=2026-02-30&to=2026-03-01', 'from=2026-05-02&to=2026-05-01', 'period=someday']) {
      expect(open(from, address)).toMatchObject({ days: {}, resettable: false })
    }
    expect(open(from, 'from=2026-05-02').days).toEqual({ from: '2026-05-02' })
  })
})

describe('address', () => {
  const offer = versions(sport('running', choices()), sport('cycling', choices(['road', 'gravel'])))
  const cyclist = sources(times(3), offer)
  const runner = sources(times(3, { leaderboard_sport_type: 'running' }), offer)

  it('opens the same sport, direction and tab for somebody with other times', () => {
    const chosen = choose(cyclist, '', { sport: 'cycling' })
    expect(open(runner, chosen).selection).toMatchObject({ sport: 'cycling', direction: 'forward', tab: 'mine' })
    const period = choose(cyclist, '', { period: 'thisYear' })
    expect(new URLSearchParams(period).get('period')).toBe('thisYear')
    expect(open(runner, period).selection).toMatchObject({ sport: 'cycling', direction: 'forward', tab: 'mine' })
  })

  it('counts unknown and foreign values as not chosen', () => {
    const { selection, resettable } = open(
      cyclist,
      'sport=curling&direction=up&gear=foreign&course=gone&subtype=x&electric=x&tab=x&from=soon',
    )
    expect(selection).toEqual({ ...resolve(cyclist).selection })
    expect(resettable).toBe(false)
  })

  it('takes the direction of the own times when a sport has none in the chosen one', () => {
    const both = versions(sport('cycling', choices(), choices()), sport('running', choices(), choices()))
    const run = { leaderboard_sport_type: 'running' }
    const back = sources([...times(3), time({ ...run, is_reverse: true })], both)
    expect(choose(back, 'direction=forward', { sport: 'running' })).toContain('direction=reverse')
    const there = sources([...times(3), time(run), ...times(2, { ...run, is_reverse: true })], both)
    expect(choose(there, 'direction=forward', { sport: 'running' })).toContain('direction=forward')
    expect(choose(sources(times(3), both), 'direction=forward', { sport: 'running' })).toContain('direction=forward')
  })

  it('drops for good what is no longer on offer, and leaves other parameters alone', () => {
    const address = choose(cyclist, 'subtype=gravel&other=1', { sport: 'running' })
    expect(address).toBe('other=1&tab=mine&sport=running&direction=forward')
  })

  it('names the course only if it is another one', () => {
    expect(choose(cyclist, '', { course: 'before' })).toContain('course=before')
    expect(choose(cyclist, 'course=before', { course: 'now' })).not.toContain('course')
  })

  it('uses one source without the other and keeps what it cannot confirm', () => {
    const withoutOwn = sources(
      undefined,
      versions(sport('cycling', choices(), undefined, 'now', { forward: 1, reverse: 4 })),
    )
    expect(open(withoutOwn, 'gear=a').selection).toMatchObject({ tab: 'mine', sport: 'cycling', direction: 'reverse' })
    expect(open(withoutOwn, 'gear=a').selection.gear).toBeUndefined()
    expect(choose(withoutOwn, 'gear=a', { period: 'today' })).toContain('gear=a')
    expect(choose(withoutOwn, 'gear=a', NO_FILTERS)).not.toContain('gear')

    const withoutVersions = sources(times(2), undefined)
    expect(open(withoutVersions, 'sport=running&course=before').selection.sport).toBe('cycling')
    const kept = choose(withoutVersions, 'sport=running&course=before', { period: 'today' })
    expect(kept).toContain('sport=running')
    expect(kept).toContain('course=before')
  })
})

describe('filters in effect', () => {
  const own = [time({ gear_id: 'a', gear_name: 'Amber' }), time({ sub_type: 'gravel' })]
  const from = sources(own, versions(sport('cycling', choices())))

  it('lets the gear rest while the leaderboard is open', () => {
    const board = open(from, 'tab=leaderboard&gear=a')
    expect(board).toMatchObject({ gearRests: true, filterCount: 0, resettable: false })
    expect(board.selection.gear).toBe('a')
    expect(leaderboardQuery(board)).not.toHaveProperty('gear_id')
    expect(performancesQuery(board, false)).toEqual({})
    expect(performancesQuery(board)).toEqual({ gear_id: 'a' })
    const address = choose(from, 'tab=leaderboard&gear=a', { tab: 'mine' })
    expect(open(from, address)).toMatchObject({ gearRests: false, filterCount: 1, resettable: true })
  })

  it('counts every filter but not the period, and resets all of them', () => {
    const address = 'sport=cycling&tab=leaderboard&course=before&subtype=gravel&gear=a&period=today'
    const all = open(from, address)
    expect(all).toMatchObject({ filterCount: 2, resettable: true })
    expect(open(from, 'period=today')).toMatchObject({ filterCount: 0, resettable: true })
    expect(choose(from, address, NO_FILTERS)).toBe('sport=cycling&tab=leaderboard&direction=forward')
  })

  it('sends the filters and the course to both lists', () => {
    const resolved = open(from, 'course=before&subtype=gravel&gear=none&period=today')
    const shared = {
      from: TODAY,
      to: TODAY,
      sub_type: 'gravel',
      scope: 'equivalence_group',
      leaderboard_equivalence_group_id: 'before',
    }
    expect(performancesQuery(resolved)).toEqual({ ...shared, gear_id: 'none' })
    expect(leaderboardQuery(resolved)).toEqual({ ...shared, sport_type: 'cycling', is_reverse: false })
    expect(performancesQuery(open(from, `course=${ALL_VERSIONS}`))).toEqual({ scope: 'sport_overall' })
  })
})

describe('empty lists', () => {
  it('offers the reset where it brings rows', () => {
    const offer = versions(sport('cycling', choices(['road'])))
    const from = sources([time({ sub_type: 'mountain' })], offer)
    const resolved = open(from, 'tab=leaderboard&subtype=mountain')
    expect(leaderboardEmptyReason(from, resolved)).toEqual({ kind: 'filtered', reset: true })
    expect(ownTimesEmptyReason(from, open(from, 'period=today'))).toEqual({ kind: 'filtered', reset: true })

    // The course of today, which a reset leads to, has no times either.
    const old = sources([], versions(sport('cycling', choices(), undefined, 'before')))
    expect(leaderboardEmptyReason(old, open(old, 'course=before&period=today'))).toEqual({
      kind: 'filtered',
      reset: false,
    })
  })

  it('leads to a course with times first, then to the other direction, then to other sports', () => {
    const old = sources([], versions(sport('cycling', choices(), choices(), 'before')))
    expect(leaderboardEmptyReason(old, resolve(old))).toEqual({
      kind: 'elsewhere',
      ways: [{ course: 'before' }],
      ownTimes: false,
    })

    const against = sources(times(150, { is_reverse: true }), versions(sport('cycling', choices())))
    const board = open(against, 'tab=leaderboard')
    expect(board.selection.direction).toBe('reverse')
    expect(leaderboardEmptyReason(against, board)).toEqual({
      kind: 'elsewhere',
      ways: [{ direction: 'forward' }],
      ownTimes: true,
    })

    const other = sources(times(1), versions(sport('running', undefined, choices())))
    expect(leaderboardEmptyReason(other, resolve(other))).toEqual({
      kind: 'elsewhere',
      ways: [{ sport: 'running', direction: 'reverse' }],
      ownTimes: true,
    })
  })

  it('leads from a sport without own times to the one with them, without a reset', () => {
    const from = sources(
      times(3, { is_reverse: true }),
      versions(sport('running', choices()), sport('cycling', choices())),
    )
    const resolved = open(from, 'sport=running')
    expect(resolved.resettable).toBe(false)
    expect(ownTimesEmptyReason(from, resolved)).toEqual({
      kind: 'elsewhere',
      ways: [{ sport: 'cycling', direction: 'reverse' }],
      ownTimes: false,
    })
    expect(ownTimesEmptyReason(from, open(from, 'sport=cycling&direction=forward'))).toMatchObject({
      ways: [{ direction: 'reverse' }],
    })
  })
})

describe('reversed segment', () => {
  it('recognizes the rides of the chosen direction, also by another copy', () => {
    const own = [time(), time({ is_reverse: true })]
    const from = sources(own, versions(sport('cycling', choices(), choices())))
    const wishes = { sport: 'cycling', direction: 'forward' }
    const anchor = anchorRide(from, resolve(from, wishes).selection)
    expect(anchoredDirection(anchor, own, wishes)).toBe('forward')
    const turned = own.map(t => ({ ...t, id: `${t.id}-copy`, is_reverse: !t.is_reverse }))
    expect(anchoredDirection(anchor, turned, wishes)).toBe('reverse')
    expect(anchoredDirection(anchor, turned, { ...wishes, direction: 'reverse' })).toBeUndefined()
  })
})
