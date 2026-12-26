import type { TFunction } from 'i18next'
import type { SegmentLeaderboardQuery, SegmentLeaderboardSport, SegmentVersions } from '@/api/segments'
import { fmtDateCompact } from '@/lib/format'

export const ALL_VERSIONS = 'all'
type Direction = 'forward' | 'reverse'
type Range = { from: string | null; until: string | null; current: boolean }
type Period = { id: string; current: boolean; ranges: Range[] }

export interface LeaderboardChoice {
  sport?: string
  period?: string
  direction?: Direction
  mine: boolean
}

export function leaderboardPeriods({ versions, sports }: Pick<SegmentVersions, 'versions' | 'sports'>): Period[] {
  // The endpoint returns chronological order. Reinsert on every occurrence
  // so the last appearance determines the position of a recurring group.
  const groups = new Map<string, Period>()
  for (const v of versions) {
    const id = v.leaderboard_group_id
    if (!id) continue
    const period: Period = groups.get(id) ?? { id, current: false, ranges: [] }
    period.current ||= v.is_current
    const last = period.ranges.at(-1)
    if (last?.until && last.until === v.valid_from_at) {
      last.until = v.valid_until_at
      last.current ||= v.is_current
    } else period.ranges.push({ from: v.valid_from_at, until: v.valid_until_at, current: v.is_current })
    groups.delete(id)
    groups.set(id, period)
  }
  const periods = [...groups.values()].reverse().sort((a, b) => Number(b.current) - Number(a.current))
  // Times whose group has no listed period can only be reached through all versions.
  const unlisted = sports.some(s => s.groups.some(g => !groups.has(g.leaderboard_group_id)))
  if (periods.length > 1 || unlisted) periods.push({ id: ALL_VERSIONS, current: false, ranges: [] })
  return periods
}

export function leaderboardPeriodLabel(period: Period, t: TFunction): string {
  if (period.id === ALL_VERSIONS) return t('segmentsList.leaderboard.overall')
  // A group can return after another course: name its earlier periods as well.
  return [...period.ranges]
    .sort((a, b) => Number(b.current) - Number(a.current))
    .map(({ from, until, current }) => {
      if (current) return t('segmentsList.leaderboard.current')
      // The upper bound is exclusive. At midnight the previous day is the last included date.
      const end = until && fmtDateCompact(Date.parse(until) - 1)
      const start = from && fmtDateCompact(from)
      if (!start) return t('segmentsList.leaderboard.until', { date: end })
      if (!end) return t('segmentsList.leaderboard.from', { date: start })
      return t('segmentsList.leaderboard.range', { start, end })
    })
    .join(', ')
}

function availability(sport: SegmentLeaderboardSport, period: string, mine: boolean) {
  let forward = 0
  let reverse = 0
  const directions = new Set<Direction>()
  for (const group of sport.groups) {
    if (period !== ALL_VERSIONS && period !== group.leaderboard_group_id) continue
    forward += group.own?.forward ?? 0
    reverse += group.own?.reverse ?? 0
    const visible = mine ? group.own : group.public
    if (visible?.forward) directions.add('forward')
    if (visible?.reverse) directions.add('reverse')
  }
  return {
    directions,
    total: forward + reverse,
    preferred: reverse > forward ? ('reverse' as const) : ('forward' as const),
  }
}

function chooseSport(sports: SegmentLeaderboardSport[], choice: LeaderboardChoice, revalidate: boolean) {
  const selected = sports.find(s => s.sport_type === choice.sport)
  const available = (s: SegmentLeaderboardSport) => availability(s, ALL_VERSIONS, choice.mine).directions.size > 0
  if (selected && (!revalidate || available(selected))) return selected
  // Public popularity, then name, is already the order on the wire.
  const candidates = revalidate ? sports.filter(available) : sports
  let best: SegmentLeaderboardSport | undefined
  let max = -1
  for (const sport of candidates) {
    const { total } = availability(sport, ALL_VERSIONS, choice.mine)
    if (total > max) {
      best = sport
      max = total
    }
  }
  return best ?? selected ?? sports[0]
}

/** Switching audience or losing a result revalidates the choice. An explicit
 * visit to an empty period or a private-only sport is always allowed. */
export function resolveLeaderboard(data: SegmentVersions, choice: LeaderboardChoice, revalidate = false) {
  const periods = leaderboardPeriods(data)
  const sport = chooseSport(data.sports, choice, revalidate)
  if (!sport || !periods.length) return null
  const reference = data.versions.find(v => v.id === data.reference_version_id)?.leaderboard_group_id
  const hasTimes = (id: string) => availability(sport, id, choice.mine).directions.size > 0
  const selected = periods.find(p => p.id === choice.period && (!revalidate || hasTimes(p.id)))
  const period = selected ?? periods.find(p => p.id === reference) ?? periods[0]
  const { directions, preferred, total } = availability(sport, period.id, choice.mine)
  const preferences = [choice.direction, preferred, 'forward', 'reverse'] as const
  const chosen = preferences.find(d => d && directions.has(d))
  const selection: LeaderboardChoice = {
    sport: sport.sport_type,
    period: period.id,
    direction: chosen,
    mine: choice.mine,
  }
  const query: SegmentLeaderboardQuery | undefined = chosen && {
    sport_type: sport.sport_type,
    is_reverse: chosen === 'reverse',
    only_mine: choice.mine,
    ...(period.id === ALL_VERSIONS
      ? { scope: 'sport_overall' }
      : { scope: 'equivalence_group', leaderboard_equivalence_group_id: period.id }),
  }
  const others = periods.filter(p => p.id !== period.id && hasTimes(p.id))
  const listed = others.filter(p => p.id !== ALL_VERSIONS)
  const alternatives = listed.length ? listed : others
  return {
    selection,
    periods,
    directions,
    query,
    alternatives,
    privateOnly:
      !choice.mine &&
      !directions.size &&
      (total > 0 || (!alternatives.length && availability(sport, ALL_VERSIONS, true).total > 0)),
  }
}
