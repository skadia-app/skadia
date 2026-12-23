import { History } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useDismissRestoreNotice, type WorkshopRestoreNotice } from '@/api/workshop'
import { secondaryClass } from '../controls'

const reasons = new Set(['history_differs', 'legacy_into_history', 'own_equipment', 'incomplete_archive'])

/** Backup records left out by a restore, summed over their kinds. */
function skippedRecords(notice: WorkshopRestoreNotice) {
  return Object.values(notice.details?.skipped ?? {}).reduce(
    (sum, count) => sum + (Number.isFinite(count) && count > 0 ? count : 0),
    0,
  )
}

/**
 * Restores that kept the account's own history. Each notice says what the
 * backup could not bring in; everything else of the backup was restored.
 */
export function RestoreNotices({
  notices,
  date,
}: {
  notices: readonly WorkshopRestoreNotice[]
  date: (value: string) => string
}) {
  const { t } = useTranslation()
  const dismiss = useDismissRestoreNotice()
  if (!notices.length) return null
  return (
    <section className="rounded-lg border border-neutral-200 px-3 py-2 dark:border-neutral-800">
      <h3 className="font-semibold">{t('workshop.review.restore.title')}</h3>
      <ul className="divide-y divide-neutral-200 text-sm dark:divide-neutral-800">
        {notices.map(notice => {
          const reason = reasons.has(notice.reason) ? notice.reason : 'other'
          const skipped = skippedRecords(notice)
          const failed = notice.details?.failed ?? 0
          return (
            <li key={notice.id} className="flex flex-wrap items-start justify-between gap-2 py-2">
              <div className="flex min-w-0 flex-1 gap-2">
                <History className="mt-0.5 h-4 w-4 shrink-0 text-neutral-500" aria-hidden="true" />
                <div className="min-w-0 space-y-1">
                  <p className="font-medium">{t(`workshop.review.restore.reasons.${reason}.title`)}</p>
                  <p className="text-neutral-700 dark:text-neutral-300">
                    {t(`workshop.review.restore.reasons.${reason}.text`)}
                  </p>
                  <p className="text-xs text-neutral-600 dark:text-neutral-400">
                    {[
                      t('workshop.review.restore.recordedAt', { date: date(notice.recordedAt) }),
                      notice.exportedAt && t('workshop.review.restore.exportedAt', { date: date(notice.exportedAt) }),
                      skipped > 0 && t('workshop.review.restore.skipped', { count: skipped }),
                      failed > 0 && t('workshop.review.restore.failed', { count: failed }),
                    ]
                      .filter(Boolean)
                      .join(' · ')}
                  </p>
                </div>
              </div>
              <button
                type="button"
                className={secondaryClass}
                disabled={dismiss.isPending}
                aria-label={t('workshop.review.restore.dismissFor', {
                  reason: t(`workshop.review.restore.reasons.${reason}.title`),
                })}
                onClick={() => dismiss.mutate(notice.id)}
              >
                {t('workshop.review.restore.dismiss')}
              </button>
            </li>
          )
        })}
      </ul>
      {dismiss.isError && (
        <p role="alert" className="py-1 text-sm text-rose-700 dark:text-rose-300">
          {t('workshop.review.restore.dismissFailed')}
        </p>
      )}
    </section>
  )
}
