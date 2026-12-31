import type { SegmentEffort, SegmentEffortComparison } from '@/api/segments'
import { fmtDuration } from '@/lib/format'

type RankedEffort = Pick<SegmentEffort, 'elapsed_time_s' | 'own_best_time_s' | 'personal_rank' | 'segment_hidden'>

/**
 * Whether the ranks of a row were computed when it was read. The own best time
 * of the ranking tells: an older server does not send it and returns stored
 * ranks, which are never shown, and a time that counts in no ranking has none.
 */
export function countsInRanking(effort: Pick<SegmentEffort, 'own_best_time_s'>): boolean {
  return effort.own_best_time_s != null
}

export interface OwnStanding {
  /** 1 to 3 among the rider's own times in the ranking. */
  rank?: 1 | 2 | 3
  /** Behind the own best time. Missing at the best time itself. */
  gapS?: number
}

/** How a time stands among the rider's own, or null if it counts in no ranking. */
export function ownStanding(effort: RankedEffort): OwnStanding | null {
  if (effort.own_best_time_s == null) return null
  const rank = effort.personal_rank
  if (rank === 1) return { rank }
  const gapS = effort.elapsed_time_s - effort.own_best_time_s
  return rank === 2 || rank === 3 ? { rank, gapS } : { gapS }
}

export interface OverallStanding {
  /** The time is the first place of the ranking. */
  record: boolean
  /** To the first place. Negative for a time that is faster and does not count among everyone. */
  gapS: number
  /** Set if the time is the entry of its rider and among the first places. */
  place?: number
  participants: number
}

/**
 * How a time compares with everyone in its ranking. Null without a comparison:
 * the time counts in no ranking, its segment is hidden, or the comparison has
 * no entry for it, as with nobody else in the ranking.
 */
export function overallStanding(
  effort: RankedEffort,
  comparison: SegmentEffortComparison | undefined,
): OverallStanding | null {
  if (!comparison || !countsInRanking(effort) || effort.segment_hidden) return null
  return {
    record: comparison.place === 1,
    gapS: effort.elapsed_time_s - comparison.best_time_s,
    place: comparison.place,
    participants: comparison.participant_count,
  }
}

/** A difference between two times with its sign: "+0:02", "−0:01". */
export function fmtTimeGap(seconds: number): string {
  return `${seconds < 0 ? '−' : '+'}${fmtDuration(Math.abs(seconds))}`
}
