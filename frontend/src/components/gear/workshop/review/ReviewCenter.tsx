import { useTranslation } from 'react-i18next'
import { useWorkshopPages } from '@/api/workshop'
import { WORKSHOP_PAGE_LIMIT } from '@/api/workshopGuard'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { linkClass } from '../controls'
import { partDate } from '../dates'
import { RestoreNotices } from './RestoreNotices'
import { TakeoverReport } from './TakeoverReport'
import type { ReviewCenterProps } from './reviewTypes'
import { LoadFailed, Loading } from '../readState'
import { useAllPages } from '../useRecords'

export function ReviewCenter({ view, inventory, moreCases, onChangeZone }: ReviewCenterProps) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  // A page that already loads the complete inventory passes it in; the center
  // then reads only the head of the view for its counts and does not page again.
  const paging = inventory === undefined
  const items = useWorkshopPages(
    paging
      ? { view: 'inventory', section: 'items', limit: WORKSHOP_PAGE_LIMIT }
      : { view: 'inventory', section: 'items', limit: 1 },
  )
  const live = items.data?.pages[0] ?? view
  const workshopZone = live?.zone ?? 'UTC'
  const active = live?.activated === true
  const restores = live?.restoreNotices ?? view?.restoreNotices ?? []
  const date = (value: string) => partDate(value, workshopZone, units.options.locale, true)
  useAllPages(items, paging)

  return (
    <section className="min-w-0 space-y-5" aria-label={t('workshop.review.title')}>
      <h2 className="text-lg font-semibold">{t('workshop.review.title')}</h2>
      {live?.takenOverAt && (
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('workshop.review.takeover.completed', { date: date(live.takenOverAt), zone: workshopZone })}
          {onChangeZone && (
            <button type="button" className={`${linkClass} ml-3`} onClick={onChangeZone}>
              {t('workshop.review.takeover.changeZone')}
            </button>
          )}
        </p>
      )}
      {active && live?.takeover?.reconciliation && (
        <TakeoverReport
          record={live.takeover.reconciliation}
          open={live.counts.legacyConflicts}
          date={date}
          zone={workshopZone}
        />
      )}
      <RestoreNotices notices={restores} date={date} />
      {items.isFetching && <Loading text={t('workshop.review.loading')} />}
      {items.isError && <LoadFailed retryText={t('workshop.review.retry')} onRetry={items.refetch} />}
      {active && items.isSuccess && (!paging || !items.hasNextPage) && !restores.length && !moreCases && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshop.review.empty')}</p>
      )}
    </section>
  )
}

/** The totals an automatic takeover compared, read-only. */
