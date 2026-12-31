import type { TFunction } from 'i18next'
import type {
  SegmentEffortCourse,
  SegmentLeaderboardQuery,
  SegmentLeaderboardSport,
  SegmentVersions,
} from '@/api/segments'
import { formatVersionRange, type VersionPeriodFormatOptions } from '@/lib/segmentVersionPeriod'

export const ALL_VERSIONS = 'all'
type Direction = 'forward' | 'reverse'
type Range = { from: string | null; until: string | null; current: boolean }
type Period = { id: string; current: boolean; ranges: Range[]; versionStarts: (string | null)[] }

export interface LeaderboardChoice {
  sport?: string
  period?: string
  direction?: Direction
  mine: boolean
  /** Calendar days, as in the date picker: empty without a limit. */
  from?: string
  to?: string
  subType?: string
  electric?: ElectricChoice
}

export type ElectricChoice = 'exclude_electric' | 'only_electric'

export interface LeaderboardFilters {
  /** In the order in which to show them. Empty unless there is a choice. */
  subTypes: string[]
  electric: boolean
}

export const NO_LEADERBOARD_FILTERS = { from: undefined, to: undefined, subType: undefined, electric: undefined }

export function hasLeaderboardFilters(choice: LeaderboardChoice): boolean {
  return !!(choice.from || choice.to || choice.subType || choice.electric)
}

/** Versions that follow each other without a gap are one range. */
function addRange(ranges: Range[], next: Range) {
  const last = ranges.at(-1)
  if (last?.until && last.until === next.from) {
    last.until = next.until
    last.current ||= next.current
  } else ranges.push(next)
}

export function leaderboardPeriods({ versions, sports }: Pick<SegmentVersions, 'versions' | 'sports'>): Period[] {
  // The endpoint returns chronological order. Reinsert on every occurrence
  // so the last appearance determines the position of a recurring group.
  const versionStarts = versions.map(v => v.valid_from_at)
  const groups = new Map<string, Period>()
  for (const v of versions) {
    const id = v.leaderboard_group_id
    if (!id) continue
    const period: Period = groups.get(id) ?? { id, current: false, ranges: [], versionStarts }
    period.current ||= v.is_current
    addRange(period.ranges, { from: v.valid_from_at, until: v.valid_until_at, current: v.is_current })
    groups.delete(id)
    groups.set(id, period)
  }
  const periods = [...groups.values()].reverse().sort((a, b) => Number(b.current) - Number(a.current))
  // Times whose group has no listed period can only be reached through all versions.
  const unlisted = sports.some(s => s.groups.some(g => !groups.has(g.leaderboard_group_id)))
  if (periods.length > 1 || unlisted) periods.push({ id: ALL_VERSIONS, current: false, ranges: [], versionStarts })
  return periods
}

export function leaderboardPeriodLabel(period: Period, t: TFunction, opts?: VersionPeriodFormatOptions): string {
  if (period.id === ALL_VERSIONS) return t('segmentsList.leaderboard.overall')
  return formatPeriodRanges(period.ranges, period.versionStarts, t, opts)
}

function formatPeriodRanges(
  ranges: Range[],
  versionStarts: (string | null)[],
  t: TFunction,
  opts?: VersionPeriodFormatOptions,
): string {
  // A group can return after another course: name its earlier periods as well.
  return [...ranges]
    .sort((a, b) => Number(b.current) - Number(a.current))
    .map(range => {
      if (range.current) return t('segmentsList.leaderboard.current')
      return formatVersionRange(range, versionStarts, t, opts)
    })
    .join(', ')
}

/**
 * The course a ranking belongs to where rankings of several segments are
 * listed, named as on the leaderboard. Undefined for the course of today.
 */
export function effortCourseLabel(
  course: SegmentEffortCourse | undefined,
  t: TFunction,
  opts?: VersionPeriodFormatOptions,
): string | undefined {
  if (!course || course.current) return undefined
  const ranges: Range[] = []
  for (const { from, until } of course.periods ?? []) {
    if (from || until) addRange(ranges, { from, until, current: false })
  }
  if (!ranges.length) return t('segmentsList.leaderboard.earlierCourse')
  return formatPeriodRanges(ranges, course.version_starts ?? [], t, opts)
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

/** What can be filtered in one direction, or undefined if the server does not filter. */
function leaderboardFilters(
  sport: SegmentLeaderboardSport,
  period: string,
  direction: Direction | undefined,
  mine: boolean,
): LeaderboardFilters | undefined {
  if (sport.groups.some(group => !group.filters)) return undefined
  const subTypes = new Set<string>()
  let electric = false
  let nonElectric = false
  for (const { leaderboard_group_id, filters } of sport.groups) {
    if (period !== ALL_VERSIONS && period !== leaderboard_group_id) continue
    const choices = direction && filters?.[mine ? 'own' : 'public']?.[direction]
    for (const subType of choices?.sub_types ?? []) subTypes.add(subType)
    electric ||= !!choices?.electric
    nonElectric ||= !!choices?.non_electric
  }
  const offered = (sport.sub_types ?? []).filter(id => subTypes.has(id))
  return { subTypes: offered.length > 1 ? offered : [], electric: electric && nonElectric }
}

/** A filter that is no longer on offer must not go on working unseen. */
function offeredFilters(choice: LeaderboardChoice, filters: LeaderboardFilters): Partial<LeaderboardChoice> {
  return {
    ...(choice.from && { from: choice.from }),
    ...(choice.to && { to: choice.to }),
    ...(choice.subType && filters.subTypes.includes(choice.subType) && { subType: choice.subType }),
    ...(choice.electric && filters.electric && { electric: choice.electric }),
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
  const filters = leaderboardFilters(sport, period.id, chosen, choice.mine)
  const selection: LeaderboardChoice = {
    sport: sport.sport_type,
    period: period.id,
    direction: chosen,
    mine: choice.mine,
    ...(filters && offeredFilters(choice, filters)),
  }
  const query: SegmentLeaderboardQuery | undefined = chosen && {
    sport_type: sport.sport_type,
    is_reverse: chosen === 'reverse',
    only_mine: choice.mine,
    ...(selection.from && { from: selection.from }),
    ...(selection.to && { to: selection.to }),
    ...(selection.subType && { sub_type: selection.subType }),
    ...(selection.electric && { electric_mode: selection.electric }),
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
    filters,
    query,
    alternatives,
    privateOnly:
      !choice.mine &&
      !directions.size &&
      (total > 0 || (!alternatives.length && availability(sport, ALL_VERSIONS, true).total > 0)),
  }
}
