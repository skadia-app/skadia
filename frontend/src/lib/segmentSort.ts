import { performanceDay, type DatedPerformance } from '@/lib/segmentOwnTimes'

/** The order of a list of times on a segment. It never changes ranks or gaps. */
export interface SegmentSort {
  by: 'time' | 'date'
  order: 'asc' | 'desc'
}

export const FASTEST_FIRST: SegmentSort = { by: 'time', order: 'asc' }

/** What a column header does: reverse its own order, or start with the fastest or the latest. */
export function toggleSort(sort: SegmentSort, by: SegmentSort['by']): SegmentSort {
  if (sort.by === by) return { by, order: sort.order === 'asc' ? 'desc' : 'asc' }
  return { by, order: by === 'time' ? 'asc' : 'desc' }
}

type SortablePerformance = DatedPerformance & { id: string; elapsed_time_s: number }

/** Equal times and days are ordered by the start of the pass, then by the id. Descending is the exact reverse. */
export function sortOwnTimes<T extends SortablePerformance>(times: readonly T[], { by, order }: SegmentSort): T[] {
  const sign = order === 'asc' ? 1 : -1
  const compareText = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)
  return times
    .map(time => ({
      time,
      day: by === 'date' ? performanceDay(time) : '',
      start: Date.parse(time.traversal_started_at ?? time.started_at),
    }))
    .sort((a, b) => {
      const primary = by === 'time' ? a.time.elapsed_time_s - b.time.elapsed_time_s : compareText(a.day, b.day)
      return sign * (primary || a.start - b.start || compareText(a.time.id, b.time.id))
    })
    .map(({ time }) => time)
}
