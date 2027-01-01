import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ALL_VERSIONS, effortCourseLabel, leaderboardPeriodLabel, leaderboardPeriods } from './segmentLeaderboard'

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

describe('courses of a leaderboard', () => {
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
