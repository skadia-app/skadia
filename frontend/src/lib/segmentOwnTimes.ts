import type { SegmentPerformance } from '@/api/segments'
import { dayIn } from '@/lib/accountDay'
import { fmtDateCompact, normTz } from '@/lib/format'

export type DatedPerformance = Pick<SegmentPerformance, 'started_at' | 'timezone' | 'day' | 'traversal_started_at'>

/** The day of the ride where it began. An older server leaves it out. */
export function performanceDay(time: DatedPerformance): string {
  return time.day ?? dayIn(new Date(time.started_at), normTz(time.timezone))
}

export function fmtPerformanceDay(time: DatedPerformance, locale?: string): string {
  return fmtDateCompact(performanceDay(time), 'UTC', locale)
}

/** Why a time has no rank. */
type UnrankedReason = 'notCounted' | 'otherVersion'

export type ComparedPerformance = SegmentPerformance & {
  /** Best time, mean and trend are made of these. */
  counts: boolean
  unranked?: UnrankedReason
}

/**
 * Whether the answer comes from a server that knows no ranks. It ignores the
 * period as well. An empty answer needs neither.
 */
export function withoutRanks(times: readonly SegmentPerformance[]): boolean {
  return times.every(time => time.ranked === undefined)
}

/** Lifts from map data have no ranking, so there all comparable times count, as with an older server. */
export function comparePerformance(time: SegmentPerformance, hasRanking: boolean): ComparedPerformance {
  const otherVersion = time.comparable === false
  if (!hasRanking || time.ranked === undefined) {
    return { ...time, counts: !otherVersion, unranked: otherVersion ? 'otherVersion' : undefined }
  }
  return {
    ...time,
    counts: time.own_rank != null,
    unranked: !time.ranked ? 'notCounted' : otherVersion ? 'otherVersion' : undefined,
  }
}

/** The own best time of the ranking. Only without a ranking it is taken from the times themselves. */
export function ownBestTime(times: readonly ComparedPerformance[]): number | null {
  const best = times.filter(time => time.counts).map(time => time.own_best_time_s ?? time.elapsed_time_s)
  return best.length ? best.reduce((a, b) => Math.min(a, b)) : null
}
