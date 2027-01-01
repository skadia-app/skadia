import { useTranslation } from 'react-i18next'
import { retryGarminFailures, type GarminFailure } from '@/api/garminConnection'
import { fmtNumber } from '@/lib/format'
import { useUser } from '@/providers/UserProvider'
import { garminDay, garminErrorLabel, garminReasonLabel, garminTime } from './garminLabels'
import { ERROR, HINT, LINK, SECONDARY } from './styles'
import { useGarminAction } from './useGarminConnection'

/** The activities that could not be imported, with the reason. */
export function GarminFailures({ failures }: { failures: readonly GarminFailure[] }) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const retry = useGarminAction(retryGarminFailures)
  return (
    <details className="rounded-lg border border-neutral-200 dark:border-neutral-800">
      <summary className="cursor-pointer px-3 py-2 text-sm font-medium text-neutral-800 dark:text-neutral-200">
        {t('garminConnection.failures', { number: fmtNumber(failures.length) })}
      </summary>
      <div className="space-y-3 border-t border-neutral-200 px-3 py-3 dark:border-neutral-800">
        <ul className="max-h-80 divide-y divide-neutral-100 overflow-y-auto dark:divide-neutral-800">
          {failures.map(f => (
            <li key={f.garmin_activity_id} className="py-2 text-sm">
              <p className="text-neutral-900 dark:text-neutral-100">
                {garminDay(f.start_day)} ·{' '}
                <a
                  href={`https://connect.garmin.com/app/activity/${f.garmin_activity_id}`}
                  target="_blank"
                  rel="noopener noreferrer"
                  className={LINK}
                >
                  {t('garminConnection.showAtGarmin')}
                </a>
              </p>
              <p className="text-neutral-600 dark:text-neutral-400">{garminReasonLabel(f.reason, t)}</p>
              <p className={HINT}>
                {f.next_attempt_at
                  ? t('garminConnection.nextAttempt', { time: garminTime(f.next_attempt_at, t, timezone) })
                  : t('garminConnection.noAttempt')}
              </p>
            </li>
          ))}
        </ul>
        {retry.error && (
          <p role="alert" className={ERROR}>
            {garminErrorLabel(retry.error, t, timezone)}
          </p>
        )}
        <button type="button" disabled={retry.isPending} onClick={() => retry.mutate()} className={SECONDARY}>
          {t('garminConnection.retryAll')}
        </button>
      </div>
    </details>
  )
}
