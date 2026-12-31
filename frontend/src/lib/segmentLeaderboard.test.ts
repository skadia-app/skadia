import { describe, expect, it } from 'vitest'
import type { SegmentLeaderboardSport, SegmentVersions } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import {
  ALL_VERSIONS,
  effortCourseLabel,
  leaderboardPeriodLabel,
  leaderboardPeriods,
  resolveLeaderboard,
} from './segmentLeaderboard'

function version(id: string, group: string, from: string | null, until: string | null, current = false) {
  return {
    id,
    leaderboard_group_id: group,
    valid_from_at: from,
    valid_until_at: until,
    is_current: current,
    position: 1,
  }
}
const old = version('one', 'old', null, '2026-12-01T00:00:00')
const current = version('two', 'new', old.valid_until_at, null, true)
function sport(
  name: string,
  forward: number,
  reverse: number,
  publicForward = true,
  publicReverse = true,
): SegmentLeaderboardSport {
  return {
    sport_type: name,
    groups: [
      {
        leaderboard_group_id: 'new',
        public: { forward: publicForward, reverse: publicReverse },
        own: { forward, reverse },
      },
    ],
  }
}
function data(...sports: SegmentLeaderboardSport[]): SegmentVersions {
  return { versions: [old, current], reference_version_id: 'two', sports }
}
describe('leaderboard filters', () => {
  const choices = (sub_types: string[], electric = false, non_electric = true) => ({
    sub_types,
    electric,
    non_electric,
  })
  function filtered(): SegmentVersions {
    const cycling = sport('cycling', 1, 0)
    const [now] = cycling.groups
    cycling.sub_types = ['gravel_cycling', 'road', 'generic']
    now.filters = {
      public: { forward: choices(['road'], true), reverse: choices(['road', 'gravel_cycling']) },
      own: { forward: choices(['road']) },
    }
    cycling.groups.push({
      ...now,
      leaderboard_group_id: 'old',
      filters: { public: { forward: choices(['generic']) }, own: {} },
    })
    return data(cycling)
  }
  it('offers a filter only where there is a choice for the course, direction and audience', () => {
    const offer = (choice: object) => resolveLeaderboard(filtered(), { mine: false, ...choice })?.filters
    expect(offer({ direction: 'forward' })).toEqual({ subTypes: [], electric: true })
    expect(offer({ direction: 'reverse' })).toEqual({ subTypes: ['gravel_cycling', 'road'], electric: false })
    expect(offer({ direction: 'forward', period: ALL_VERSIONS })).toEqual({
      subTypes: ['road', 'generic'],
      electric: true,
    })
    expect(offer({ mine: true })).toEqual({ subTypes: [], electric: false })
  })
  it('drops a filter that is no longer on offer and keeps the days', () => {
    const choice = {
      mine: false,
      from: '2026-12-01',
      to: '',
      subType: 'gravel_cycling',
      electric: 'only_electric' as const,
    }
    const reverse = resolveLeaderboard(filtered(), { ...choice, direction: 'reverse' })
    expect(reverse?.query).toMatchObject({ from: '2026-12-01', sub_type: 'gravel_cycling' })
    expect(reverse?.query).not.toHaveProperty('to')
    expect(reverse?.query).not.toHaveProperty('electric_mode')
    const forward = resolveLeaderboard(filtered(), { ...choice, direction: 'forward' })
    expect(forward?.query).toMatchObject({ from: '2026-12-01', electric_mode: 'only_electric' })
    expect(forward?.query).not.toHaveProperty('sub_type')
  })
  it('sends no filter without an offer', () => {
    const board = resolveLeaderboard(data(sport('cycling', 1, 0)), {
      mine: false,
      from: '2026-12-01',
      electric: 'only_electric',
    })
    expect(board?.filters).toBeUndefined()
    expect(board?.query).not.toHaveProperty('from')
    expect(board?.query).not.toHaveProperty('electric_mode')
  })
})
describe('leaderboard choices', () => {
  it('starts with the most frequent own sport across groups, otherwise the first public sport', () => {
    const cycling = sport('cycling', 3, 0)
    const running = sport('running', 1, 1)
    running.groups.push({ ...running.groups[0], leaderboard_group_id: 'old' })
    expect(resolveLeaderboard(data(cycling, running), { mine: false })?.selection).toEqual({
      sport: 'running',
      direction: 'forward',
      period: 'new',
      mine: false,
    })
    expect(
      resolveLeaderboard(data(sport('running', 0, 0), sport('cycling', 0, 0)), { mine: false })?.selection.sport,
    ).toBe('running')
  })
  it('links to own times even if the private sport was ridden only in a previous period', () => {
    const privateSport = sport('cycling', 1, 0, false, false)
    privateSport.groups[0].leaderboard_group_id = 'old'
    const values = data(privateSport)
    expect(resolveLeaderboard(values, { mine: false })?.privateOnly).toBe(true)
    expect(resolveLeaderboard(values, { mine: true })?.alternatives.map(p => p.id)).toEqual(['old'])
  })
  it('uses the available direction, even when the most frequent own direction is private', () => {
    const values = data(sport('cycling', 0, 150, true, false))
    expect(resolveLeaderboard(values, { mine: false })?.selection.direction).toBe('forward')
    expect(resolveLeaderboard(values, { mine: true })?.selection.direction).toBe('reverse')
    expect(resolveLeaderboard(data(sport('cycling', 0, 0, false, true)), { mine: false })?.selection.direction).toBe(
      'reverse',
    )
    expect(resolveLeaderboard(data(sport('cycling', 3, 150)), { mine: false })?.selection.direction).toBe('reverse')
  })
  it('keeps choices across audiences, then drops a vanished direction, period or sport', () => {
    const values = data(sport('cycling', 5, 1), sport('running', 2, 1))
    const choice = { sport: 'running', period: ALL_VERSIONS, direction: 'reverse' as const, mine: true }
    expect(resolveLeaderboard(values, choice, true)?.selection).toEqual(choice)
    const reduced = { ...values, versions: [current], sports: [sport('running', 2, 0)] }
    expect(resolveLeaderboard(reduced, choice, true)?.selection).toEqual({
      ...choice,
      period: 'new',
      direction: 'forward',
    })
    expect(resolveLeaderboard(data(sport('cycling', 3, 1)), choice, true)?.selection.sport).toBe('cycling')
    expect(
      resolveLeaderboard(data(sport('cycling', 3, 1), sport('running', 0, 0)), choice, true)?.selection.sport,
    ).toBe('cycling')
  })
  it('coalesces adjacent periods and lists separated intervals newest group first', () => {
    const periods = leaderboardPeriods({
      sports: [],
      versions: [
        version('a', 'old', null, '2026-10-01T00:00:00'),
        version('b', 'old', '2026-10-01T00:00:00', '2026-12-01T00:00:00'),
        version('c', 'middle', '2026-12-01T00:00:00', '2026-12-05T00:00:00'),
        version('d', 'old', '2026-12-05T00:00:00', '2026-12-08T00:00:00'),
        version('e', 'now', '2026-12-08T00:00:00', null, true),
      ],
    })
    expect(periods.map(p => p.id)).toEqual(['now', 'old', 'middle', ALL_VERSIONS])
    expect(leaderboardPeriodLabel(periods[1], i18n.t)).toBe('bis 30.11.2026, 05.12.2026 – 07.12.2026')
  })
  it('names the earlier periods of the current group as well', () => {
    const [now] = leaderboardPeriods({
      sports: [],
      versions: [
        old,
        version('two', 'new', old.valid_until_at, '2026-12-05T00:00:00'),
        version('three', 'old', '2026-12-05T00:00:00', null, true),
      ],
    })
    expect(leaderboardPeriodLabel(now, i18n.t)).toBe('Aktuell, bis 30.11.2026')
  })
  it('keeps times without a listed period reachable through all versions', () => {
    const lost = sport('cycling', 1, 0)
    lost.groups[0].leaderboard_group_id = 'lost'
    const values = { ...data(lost), versions: [current] }
    const board = resolveLeaderboard(values, { mine: false })
    expect(board?.alternatives.map(p => p.id)).toEqual([ALL_VERSIONS])
    expect(board?.privateOnly).toBe(false)
    const ungrouped = { ...values, versions: [{ ...current, leaderboard_group_id: '' }] }
    expect(resolveLeaderboard(ungrouped, { mine: false })?.query?.scope).toBe('sport_overall')
  })
  it('uses the supplied past or future reference without inventing a current period', () => {
    for (const reference of ['one', 'two']) {
      const values = {
        ...data(sport('cycling', 1, 0)),
        versions: [old, { ...current, is_current: false }],
        reference_version_id: reference,
      }
      const board = resolveLeaderboard(values, { mine: false })
      expect(board?.selection.period).toBe(reference === 'one' ? 'old' : 'new')
      expect(board?.periods.some(p => p.current)).toBe(false)
    }
    expect(resolveLeaderboard({ versions: [], sports: [] }, { mine: false })).toBeNull()
  })
  it('shows clock time when a period starts off midnight or two versions start on the same day', () => {
    const periods = leaderboardPeriods({
      sports: [],
      versions: [
        version('a', 'old', null, '2026-12-01T00:00:00'),
        version('b', 'mid', '2026-12-01T00:00:00', '2026-12-01T14:30:00'),
        version('c', 'now', '2026-12-01T14:30:00', null, true),
      ],
    })
    const mid = periods.find(p => p.id === 'mid')
    expect(mid).toBeDefined()
    expect(leaderboardPeriodLabel(mid!, i18n.t)).toBe('01.12.2026, 00:00 – 01.12.2026, 14:30')
    const oldPeriod = periods.find(p => p.id === 'old')
    expect(oldPeriod).toBeDefined()
    expect(leaderboardPeriodLabel(oldPeriod!, i18n.t)).toBe('bis 30.11.2026')
  })
})

describe('course of a ranking in a list of several segments', () => {
  it('has no label for the course of today or a time without a ranking', () => {
    expect(effortCourseLabel({ current: true }, i18n.t)).toBeUndefined()
    expect(effortCourseLabel(undefined, i18n.t)).toBeUndefined()
  })
  it('names the periods as the leaderboard does, joining versions that follow each other', () => {
    const course = {
      current: false,
      periods: [
        { from: null, until: '2026-11-10T00:00:00' },
        { from: '2026-11-10T00:00:00', until: '2026-12-01T00:00:00' },
        { from: '2026-12-05T00:00:00', until: '2026-12-08T00:00:00' },
      ],
      version_starts: [
        null,
        '2026-11-10T00:00:00',
        '2026-12-01T00:00:00',
        '2026-12-05T00:00:00',
        '2026-12-08T00:00:00',
      ],
    }
    expect(effortCourseLabel(course, i18n.t)).toBe('bis 30.11.2026, 05.12.2026 – 07.12.2026')
  })
  it('calls a course without a listed period an earlier course', () => {
    expect(effortCourseLabel({ current: false }, i18n.t)).toBe('Frühere Strecke')
    expect(effortCourseLabel({ current: false, periods: [{ from: null, until: null }] }, i18n.t)).toBe(
      'Frühere Strecke',
    )
  })
})
