import type { TFunction } from 'i18next'
import type { CareRow } from './types'
import type { DueState, Notice, NoticeCounts, NoticeFilter, TaskStatus } from '@/api/workshop'

export type CareState = DueState | 'wearLimit' | 'retired'
type ReportedState = NonNullable<TaskStatus['reported']>
/** How much a reminder presses: due work, work that is due soon, an open question, or nothing. */
export type Attention = 'due' | 'soon' | 'clarify' | 'none'

export interface Reminder {
  state: CareState
  /** What earlier records said while the counter itself is still unproven. */
  reported?: ReportedState
}

export const noticeFilters: NoticeFilter[] = ['all', 'open', 'due', 'dueSoon', 'measurement', 'unclear']

export function reminder(notice: Pick<Notice, 'state' | 'task'>): Reminder {
  return { state: notice.state, reported: notice.task?.reported }
}

export function attention({ state, reported }: Reminder): Attention {
  if (state === 'overdue' || state === 'due' || state === 'wearLimit') return 'due'
  if (state === 'dueSoon' || (state === 'unclear' && reported)) return 'soon'
  return state === 'unclear' ? 'clarify' : 'none'
}

/** The client's counterpart of the server's notice filters, for lists that are already loaded. */
export function matchesFilter(item: Reminder, filter: NoticeFilter) {
  switch (filter) {
    case 'all':
      return true
    case 'open':
      return attention(item) === 'due' || attention(item) === 'soon'
    case 'due':
      return attention(item) === 'due'
    case 'measurement':
      return item.state === 'wearLimit'
    default:
      return item.state === filter
  }
}

/** The number the server gives for each list filter. */
export function filterCount(filter: NoticeFilter, counts: NoticeCounts) {
  return filter === 'measurement' ? counts.measurements : counts[filter]
}

/** A list filter with the number of its matches; what is due says how much of it lies in stock. */
export function filterText(filter: NoticeFilter, counts: NoticeCounts | undefined, t: TFunction) {
  const state = t(`workshop.care.filters.${filter}`)
  if (!counts) return state
  const text = t('workshop.care.stateHeading', { state, count: filterCount(filter, counts) })
  return filter === 'due' && counts.stored
    ? `${text} (${t('workshop.care.counts.stored', { count: counts.stored })})`
    : text
}

/** What is due now, due soon and to be clarified, most urgent first; every page words it with this function. */
export function countTexts(
  counts: Pick<NoticeCounts, 'due' | 'dueSoon' | 'unclear'> & Partial<Pick<NoticeCounts, 'stored'>>,
  t: TFunction,
) {
  const texts = (['due', 'dueSoon', 'unclear'] as const).flatMap(state =>
    counts[state] ? [t(`workshop.care.counts.${state}`, { count: counts[state] })] : [],
  )
  if (counts.due && counts.stored) texts[0] += ` (${t('workshop.care.counts.stored', { count: counts.stored })})`
  return texts
}

const kept = (state?: string) => state === 'stored' || state === 'new'

/** Whether a row is stock, itself or through the equipment it belongs to. Stock is listed after everything in use. */
export function isStored(row: CareRow, gears: ReadonlyMap<string, CareRow>) {
  return kept(row.today?.state) || kept(gears.get(row.today?.gearId ?? row.today?.presumedGearId ?? '')?.today?.state)
}
