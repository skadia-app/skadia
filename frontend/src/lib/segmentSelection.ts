import {
  isImportedLift,
  NO_GEAR,
  NO_SUB_TYPE,
  type Segment,
  type SegmentLeaderboardQuery,
  type SegmentPerformance,
  type SegmentPerformancesQuery,
  type SegmentVersions,
} from '@/api/segments'
import { addDays, presetToRange } from '@/lib/accountDay'
import { isCalendarDay } from '@/lib/dateUtils'
import { segmentHasDirection } from '@/lib/segmentDirection'
import { ALL_VERSIONS, leaderboardPeriods } from '@/lib/segmentLeaderboard'
import { FASTEST_FIRST, isSameSort, type SegmentSort, sortName, sortNamed } from '@/lib/segmentSort'
import { activeSegmentTab, SEGMENT_TAB_PARAM, type SegmentTab, segmentTabs } from '@/lib/segmentTabs'

// The one selection of the segment page. The address holds what somebody asked
// for; resolveSelection turns it into what applies, and everything else on the
// page reads only that.

export type Direction = 'forward' | 'reverse'

/** A word means the day, month or year that is current when the page is open. */
export const PERIOD_WORDS = ['thisYear', 'thisMonth', 'yesterday', 'today'] as const
type PeriodWord = (typeof PERIOD_WORDS)[number]
/** Calendar days, both included. */
export interface DayRange {
  from?: string
  to?: string
}

export interface SelectionWishes {
  tab?: string
  sport?: string
  direction?: string
  /** A comparison group of versions, or ALL_VERSIONS. */
  course?: string
  period?: PeriodWord | DayRange
  subType?: string
  electric?: string
  /** An id, or NO_GEAR. */
  gear?: string
  /** The order of both lists. */
  sort?: SegmentSort
}

export interface SegmentSelection extends SelectionWishes {
  tab: SegmentTab
  sort: SegmentSort
  direction: Direction
  electric?: 'exclude_electric' | 'only_electric'
}

/** What the selection reads of an own time. */
export type OwnTime = Pick<
  SegmentPerformance,
  | 'id'
  | 'activity_id'
  | 'started_at'
  | 'traversal_started_at'
  | 'sport_type'
  | 'leaderboard_sport_type'
  | 'sub_type'
  | 'is_electric'
  | 'gear_id'
  | 'gear_name'
  | 'is_reverse'
  | 'other_copies'
  | 'comparable'
>

export interface SelectionSources {
  segment: Pick<Segment, 'segment_type' | 'course_kind' | 'osm_lift_id' | 'visibility'>
  /** Own times are only there for somebody signed in. */
  signedIn: boolean
  /** All own times, without period and filters. Undefined if they could not be loaded. */
  own?: OwnTime[]
  /** Undefined if they could not be loaded. */
  versions?: SegmentVersions
  /** False if a server ignores subtype, e-bike, gear and course. */
  filterable: boolean
}

interface SelectionOffer {
  tabs: SegmentTab[]
  sports: string[]
  /** Empty for a course without a direction. */
  directions: Direction[]
  /** The following are empty or false unless there is a choice. */
  courses: ReturnType<typeof leaderboardPeriods>
  subTypes: string[]
  electric: boolean
  gears: { id: string; name: string }[]
}

export interface ResolvedSelection {
  selection: SegmentSelection
  offer: SelectionOffer
  /** The course of today, or the last one that was valid. */
  defaultCourse?: string
  /** The days of the period, empty without a limit. */
  days: DayRange
  /** The leaderboard is open: the gear is kept but has no effect. */
  gearRests: boolean
  /** Filters in effect besides the period. */
  filterCount: number
  resettable: boolean
}

export const NO_FILTERS = {
  period: undefined,
  course: undefined,
  subType: undefined,
  electric: undefined,
  gear: undefined,
} satisfies SelectionWishes

const DIRECTIONS: Direction[] = ['forward', 'reverse']

const tabsOf = ({ segment, signedIn }: SelectionSources) => segmentTabs(segment, signedIn)
const hasLeaderboard = (sources: SelectionSources) => tabsOf(sources).includes('leaderboard')

const sportOf = (time: OwnTime) => time.leaderboard_sport_type || time.sport_type
const directionOf = (time: OwnTime): Direction => (time.is_reverse ? 'reverse' : 'forward')

interface SportTimes {
  sport: string
  own: Record<Direction, number>
  public: Record<Direction, boolean>
  latest: number
}

const ownCount = ({ own }: SportTimes) => own.forward + own.reverse
const ownDirection = ({ own }: SportTimes): Direction => (own.reverse > own.forward ? 'reverse' : 'forward')

/**
 * What there are times for, most own times first, then in the public order of
 * the server. A course without a direction counts as forward: own times all
 * belong together there, and the leaderboard is asked for the course direction.
 */
function timesBySport(sources: SelectionSources): SportTimes[] {
  const { segment, own, versions } = sources
  const directed = segmentHasDirection(segment)
  const listed = hasLeaderboard(sources)
  const sports = new Map<string, SportTimes>()
  const entry = (sport: string) => {
    let times = sports.get(sport)
    if (!times) {
      times = { sport, own: { forward: 0, reverse: 0 }, public: { forward: false, reverse: false }, latest: 0 }
      sports.set(sport, times)
    }
    return times
  }
  for (const { sport_type, groups } of versions?.sports ?? []) {
    const times = entry(sport_type)
    for (const group of groups) {
      times.public.forward ||= listed && group.public.forward
      times.public.reverse ||= listed && directed && group.public.reverse
      if (own) continue
      // Without the own times themselves, their numbers in this answer count.
      times.own.forward += group.own?.forward ?? 0
      times.own[directed ? 'reverse' : 'forward'] += group.own?.reverse ?? 0
    }
  }
  for (const time of own ?? []) {
    const times = entry(sportOf(time))
    times.own[directed ? directionOf(time) : 'forward'] += 1
    times.latest = Math.max(times.latest, Date.parse(time.started_at) || 0)
  }
  return [...sports.values()]
    .filter(times => ownCount(times) > 0 || times.public.forward || times.public.reverse)
    .sort((a, b) => ownCount(b) - ownCount(a) || b.latest - a.latest)
}

function preferredDirection(times: SportTimes): Direction {
  if (ownCount(times) > 0) return ownDirection(times)
  return times.public.forward ? 'forward' : 'reverse'
}

/** Whether an own time belongs to the sport and direction of a selection. */
export function isSelected({ segment }: SelectionSources, { sport, direction }: SegmentSelection) {
  const directed = segmentHasDirection(segment)
  return (time: OwnTime) => sportOf(time) === sport && (!directed || directionOf(time) === direction)
}

/** What the times of a sport, direction and course can be filtered by. */
function offeredFilters(sources: SelectionSources, selection: SegmentSelection) {
  const { own, versions } = sources
  const sport = versions?.sports?.find(s => s.sport_type === selection.sport)
  const copies = (own ?? [])
    .filter(isSelected(sources, selection))
    .flatMap(time => [time, ...(time.other_copies ?? [])])
  const choices = (sport?.groups ?? []).flatMap(group => {
    const onCourse = selection.course === ALL_VERSIONS || selection.course === group.leaderboard_group_id
    return [
      hasLeaderboard(sources) && onCourse && group.filters?.public[selection.direction],
      // Own times of other courses are listed as well.
      !own && group.filters?.own?.[selection.direction],
    ].filter(choice => !!choice)
  })

  const subTypes = new Set([
    ...choices.flatMap(choice => choice.sub_types),
    ...copies.map(copy => copy.sub_type || NO_SUB_TYPE),
  ])
  // Subtypes of times that count in no ranking are missing in the order of the server.
  const order = [...(sport?.sub_types ?? []), ...[...subTypes].sort()]
  const gears = new Map<string, string>()
  for (const { gear_id, gear_name } of copies) if (gear_id) gears.set(gear_id, gear_name ?? '')
  const gearOffer = [...gears].map(([id, name]) => ({ id, name })).sort((a, b) => a.name.localeCompare(b.name))
  if (copies.some(copy => !copy.gear_id)) gearOffer.push({ id: NO_GEAR, name: '' })
  return {
    subTypes: subTypes.size > 1 ? [...new Set(order)].filter(id => subTypes.has(id)) : [],
    electric:
      (choices.some(choice => choice.electric) || copies.some(copy => copy.is_electric)) &&
      (choices.some(choice => choice.non_electric) || copies.some(copy => !copy.is_electric)),
    gears: gearOffer.length > 1 ? gearOffer : [],
  }
}

function periodDays(period: SelectionWishes['period'], today: string): DayRange {
  switch (period) {
    case undefined:
      return {}
    case 'today':
      return { from: today, to: today }
    case 'yesterday': {
      const day = addDays(today, -1)
      return { from: day, to: day }
    }
    case 'thisMonth':
    case 'thisYear':
      return presetToRange(period, today)
    default:
      return period
  }
}

/** Turns wishes into a selection that exists here. What is unknown or not on offer counts as not chosen. */
export function resolveSelection(sources: SelectionSources, wishes: SelectionWishes, today: string): ResolvedSelection {
  const { segment, versions, filterable } = sources
  const sports = timesBySport(sources)
  const chosen = sports.find(s => s.sport === wishes.sport) ?? sports[0]
  const directed = segmentHasDirection(segment)
  const directions = directed && chosen ? DIRECTIONS.filter(d => chosen.own[d] > 0 || chosen.public[d]) : []

  const tabs = tabsOf(sources)
  // After a failure it is open whether there are own times.
  const hasOwnTimes = sports.some(s => ownCount(s) > 0) || (sources.own ? false : undefined)
  const tab = activeSegmentTab(tabs, wishes.tab, hasOwnTimes) ?? 'leaderboard'

  // A lift from map data has no ranking, so its versions make no difference.
  const allCourses =
    versions && !isImportedLift(segment)
      ? leaderboardPeriods({ versions: versions.versions, sports: versions.sports ?? [] })
      : []
  const reference = versions?.versions.find(v => v.id === versions.reference_version_id)?.leaderboard_group_id
  const defaultCourse = (allCourses.find(c => c.id === reference) ?? allCourses[0])?.id
  const courses = filterable && allCourses.length > 1 ? allCourses : []

  const selection: SegmentSelection = {
    tab,
    sport: chosen?.sport,
    direction:
      directions.find(d => d === wishes.direction) ?? (directed && chosen ? preferredDirection(chosen) : 'forward'),
    course: courses.find(c => c.id === wishes.course)?.id ?? defaultCourse,
    period: wishes.period,
    sort: wishes.sort ?? FASTEST_FIRST,
  }
  const filters = filterable ? offeredFilters(sources, selection) : { subTypes: [], electric: false, gears: [] }
  selection.subType = filters.subTypes.find(id => id === wishes.subType)
  if (filters.electric && (wishes.electric === 'exclude_electric' || wishes.electric === 'only_electric')) {
    selection.electric = wishes.electric
  }
  selection.gear = filters.gears.find(({ id }) => id === wishes.gear)?.id

  const gearRests = tab === 'leaderboard'
  const filterCount = [
    selection.course !== defaultCourse,
    selection.subType,
    selection.electric,
    !gearRests && selection.gear,
  ].filter(Boolean).length
  return {
    selection,
    offer: { tabs, sports: sports.map(s => s.sport), directions, courses, ...filters },
    defaultCourse,
    days: periodDays(selection.period, today),
    gearRests,
    filterCount,
    resettable: filterCount > 0 || !!selection.period,
  }
}

// Address

const PARAMS = {
  tab: SEGMENT_TAB_PARAM,
  sport: 'sport',
  direction: 'direction',
  course: 'course',
  subType: 'subtype',
  electric: 'electric',
  gear: 'gear',
} as const
type PlainField = keyof typeof PARAMS
const PLAIN_FIELDS = Object.keys(PARAMS) as PlainField[]

function readPeriod(params: URLSearchParams): SelectionWishes['period'] {
  const word = PERIOD_WORDS.find(w => w === params.get('period'))
  if (word) return word
  const from = params.get('from') || undefined
  const to = params.get('to') || undefined
  const valid = [from, to].every(day => !day || isCalendarDay(day)) && !(from && to && from > to)
  return valid && (from || to) ? { from, to } : undefined
}

export function readWishes(params: URLSearchParams): SelectionWishes {
  const plain = PLAIN_FIELDS.map(field => [field, params.get(PARAMS[field]) || undefined])
  return { ...Object.fromEntries(plain), period: readPeriod(params), sort: sortNamed(params.get('sort')) }
}

/** Another sport keeps the direction, unless the own times of that sport are all in the other one. */
function directionFor(
  sources: SelectionSources,
  { sport }: SelectionWishes,
  before: SegmentSelection,
): SelectionWishes {
  const times = sport ? timesBySport(sources).find(s => s.sport === sport) : undefined
  return times && ownCount(times) > 0 && !times.own[before.direction] ? { direction: ownDirection(times) } : {}
}

/**
 * The address after a choice. It then names tab, sport and direction as well, so
 * that a link opens the same view for somebody with other times. As long as one
 * source is missing, what only that one could confirm stays in the address.
 */
export function addressAfter(
  params: URLSearchParams,
  sources: SelectionSources,
  wishes: SelectionWishes,
  change: SelectionWishes,
  today: string,
): URLSearchParams {
  const before = resolveSelection(sources, wishes, today).selection
  const { selection, defaultCourse } = resolveSelection(
    sources,
    { ...before, ...directionFor(sources, change, before), ...change },
    today,
  )
  const complete = !!sources.own && !!sources.versions
  const next = new URLSearchParams(params)
  const write = (name: string, value: string | undefined) => (value ? next.set(name, value) : next.delete(name))
  for (const field of PLAIN_FIELDS) {
    const unconfirmed = !complete && !!wishes[field] && wishes[field] !== before[field]
    if (unconfirmed && !(field in change)) continue
    const implied =
      (field === 'course' && selection.course === defaultCourse) ||
      (field === 'direction' && !segmentHasDirection(sources.segment))
    write(PARAMS[field], implied ? undefined : selection[field])
  }
  const { period } = selection
  const range = typeof period === 'object' ? period : undefined
  write('period', typeof period === 'string' ? period : undefined)
  write('from', range?.from)
  write('to', range?.to)
  write('sort', isSameSort(selection.sort, FASTEST_FIRST) ? undefined : sortName(selection.sort))
  return next
}

// The direction is relative to the course of today. After the segment is
// reversed, the choice stays on the same rides, recognized by one of them.

export interface RideAnchor {
  sport: string
  direction: Direction
  ride: string
}

const rideKey = (time: OwnTime) => `${time.activity_id}/${time.traversal_started_at ?? time.id}`

export function anchorRide(sources: SelectionSources, selection: SegmentSelection): RideAnchor | undefined {
  const time = segmentHasDirection(sources.segment) && sources.own?.find(isSelected(sources, selection))
  return time ? { sport: sportOf(time), direction: selection.direction, ride: rideKey(time) } : undefined
}

/** The direction the anchored ride has now, if the wish still is the one it was anchored for. */
export function anchoredDirection(
  anchor: RideAnchor | undefined,
  own: OwnTime[] | undefined,
  wishes: SelectionWishes,
): Direction | undefined {
  if (!anchor || wishes.direction !== anchor.direction || wishes.sport !== anchor.sport) return undefined
  const time = own?.find(t => sportOf(t) === anchor.sport && rideKey(t) === anchor.ride)
  return time && directionOf(time)
}

// Requests

/** The same sport, direction and course without period and filters. */
export function withoutFilters(resolved: ResolvedSelection): ResolvedSelection {
  const { selection } = resolved
  return { ...resolved, days: {}, selection: { ...selection, ...NO_FILTERS, course: selection.course } }
}

function courseQuery(course: string): Pick<SegmentLeaderboardQuery, 'scope' | 'leaderboard_equivalence_group_id'> {
  return course === ALL_VERSIONS
    ? { scope: 'sport_overall' }
    : { scope: 'equivalence_group', leaderboard_equivalence_group_id: course }
}

function filterQuery({ selection, days }: ResolvedSelection) {
  return {
    ...(days.from && { from: days.from }),
    ...(days.to && { to: days.to }),
    ...(selection.subType && { sub_type: selection.subType }),
    ...(selection.electric && { electric_mode: selection.electric }),
  }
}

/**
 * The own times of all sports and directions; the page shows those of the
 * selection. Empty if nothing is set, so it is the request behind the offer.
 * `withGear` is false for what stands next to the leaderboard while the gear rests.
 */
export function performancesQuery(resolved: ResolvedSelection, withGear = true): SegmentPerformancesQuery {
  const { selection, defaultCourse } = resolved
  return {
    ...filterQuery(resolved),
    ...(withGear && selection.gear && { gear_id: selection.gear }),
    ...(selection.course && selection.course !== defaultCourse && courseQuery(selection.course)),
  }
}

/** Undefined without a sport, a course or a leaderboard. */
export function leaderboardQuery(resolved: ResolvedSelection): SegmentLeaderboardQuery | undefined {
  const { sport, course, direction } = resolved.selection
  if (!sport || !course || !resolved.offer.tabs.includes('leaderboard')) return undefined
  return {
    sport_type: sport,
    is_reverse: direction === 'reverse',
    ...filterQuery(resolved),
    ...courseQuery(course),
  }
}

// Empty lists

export type EmptyReason =
  /** Nothing matches the period and the filters. `reset` says whether a reset brings rows. */
  | { kind: 'filtered'; reset: boolean }
  /** No times in this selection. Each way is a change that leads to some. */
  | { kind: 'elsewhere'; ways: SelectionWishes[]; ownTimes: boolean }
  /** No times at all. */
  | { kind: 'none' }

/** The other direction of the sport if it has times, otherwise the other sports. */
function waysToTimes(
  sources: SelectionSources,
  { sport, direction }: SegmentSelection,
  has: (times: SportTimes, direction: Direction) => boolean,
  preferred: (times: SportTimes) => Direction,
): SelectionWishes[] {
  const sports = timesBySport(sources)
  const other: Direction = direction === 'forward' ? 'reverse' : 'forward'
  if (sports.some(s => s.sport === sport && has(s, other))) return [{ direction: other }]
  return sports
    .filter(s => s.sport !== sport && DIRECTIONS.some(d => has(s, d)))
    .map(s => ({ sport: s.sport, direction: preferred(s) }))
}

/** Why the list of own times has no rows. */
export function ownTimesEmptyReason(sources: SelectionSources, resolved: ResolvedSelection): EmptyReason {
  const { selection, resettable } = resolved
  const sports = timesBySport(sources)
  if (!sports.some(s => ownCount(s) > 0)) return { kind: 'none' }
  if (sports.some(s => s.sport === selection.sport && s.own[selection.direction] > 0)) {
    return { kind: 'filtered', reset: resettable }
  }
  const ways = waysToTimes(sources, selection, (times, d) => times.own[d] > 0, ownDirection)
  return { kind: 'elsewhere', ways, ownTimes: false }
}

/** Whether own times lie on the chosen course. The own times only know whether they lie on the usual one. */
function hasOwnTimesOnCourse(sources: SelectionSources, { selection, defaultCourse }: ResolvedSelection) {
  const { sport, direction, course } = selection
  const directed = segmentHasDirection(sources.segment)
  const groups = sources.versions?.sports?.find(s => s.sport_type === sport)?.groups ?? []
  const counted = groups.some(({ leaderboard_group_id: id, own }) => {
    const times = directed ? own?.[direction] : (own?.forward ?? 0) + (own?.reverse ?? 0)
    return !!times && (course === ALL_VERSIONS || course === id)
  })
  // Times that count in no ranking are missing in those numbers.
  const onUsual = (time: OwnTime) => course === ALL_VERSIONS || (course === defaultCourse && time.comparable !== false)
  return counted || !!sources.own?.filter(isSelected(sources, selection)).some(onUsual)
}

/** Why the leaderboard has no rows. `ownTimes` says that own times exist here which do not count publicly. */
export function leaderboardEmptyReason(sources: SelectionSources, resolved: ResolvedSelection): EmptyReason {
  const { selection, defaultCourse, resettable } = resolved
  const { sport, direction, course } = selection
  const groups = sources.versions?.sports?.find(s => s.sport_type === sport)?.groups ?? []
  const listed = groups.filter(group => group.public[direction]).map(group => group.leaderboard_group_id)
  const hasTimes = (id: string | undefined) => (id === ALL_VERSIONS ? listed.length > 0 : !!id && listed.includes(id))
  if (hasTimes(course)) return { kind: 'filtered', reset: resettable && hasTimes(defaultCourse) }

  const others = resolved.offer.courses.filter(c => c.id !== course && hasTimes(c.id))
  const versions = others.filter(c => c.id !== ALL_VERSIONS)
  const courses = (versions.length ? versions : others).map(c => ({ course: c.id }))
  const ways = courses.length
    ? courses
    : waysToTimes(
        sources,
        selection,
        (times, d) => times.public[d],
        times => (times.public.forward ? 'forward' : 'reverse'),
      )
  const ownTimes = hasOwnTimesOnCourse(sources, resolved)
  return ways.length || ownTimes ? { kind: 'elsewhere', ways, ownTimes } : { kind: 'none' }
}
