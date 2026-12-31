import type { TFunction } from 'i18next'
import type { SegmentEffortCourse, SegmentVersions } from '@/api/segments'
import { formatVersionRange, type VersionPeriodFormatOptions } from '@/lib/segmentVersionPeriod'

export const ALL_VERSIONS = 'all'
type Range = { from: string | null; until: string | null; current: boolean }
type Period = { id: string; current: boolean; ranges: Range[]; versionStarts: (string | null)[] }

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
