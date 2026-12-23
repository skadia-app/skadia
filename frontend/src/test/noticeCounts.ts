import { matchesFilter, reminder } from '@/components/gear/workshop/maintenance/noticeState'
import type { Notice, NoticeCounts } from '@/api/workshop'

export function noticeCounts(counts: Partial<NoticeCounts> = {}): NoticeCounts {
  const none = { open: 0, tasks: 0, measurements: 0, rotations: 0, parts: 0, unclear: 0 }
  return { ...none, all: 0, due: 0, dueSoon: 0, current: 0, stored: 0, ...counts }
}

/** Counts a list like the server's notice board. */
export function countNotices(rows: readonly Notice[]): NoticeCounts {
  const count = (filter: Parameters<typeof matchesFilter>[1]) =>
    rows.filter(notice => matchesFilter(reminder(notice), filter)).length
  return noticeCounts({
    all: count('all'),
    open: count('open'),
    due: count('due'),
    dueSoon: count('dueSoon'),
    unclear: count('unclear'),
    measurements: count('measurement'),
    stored: rows.filter(notice => notice.stored && matchesFilter(reminder(notice), 'due')).length,
  })
}
