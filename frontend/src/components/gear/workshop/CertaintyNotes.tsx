import { useTranslation } from 'react-i18next'
import type { MetricCertainty } from '@/api/workshop'

/** Why a counted value is not exact: gaps in the history, uses without this value, or facts still to be checked. */
export function CertaintyNotes({
  reading,
  minimum,
  className,
}: {
  reading: MetricCertainty & { conflict?: boolean; provisional?: boolean }
  /** The proven amount in display form; it accompanies an estimate. */
  minimum: string
  className?: string
}) {
  const { t } = useTranslation()
  const open = 'text-amber-800 dark:text-amber-300'
  return (
    <>
      {reading.certainty === 'estimate' && (
        <p className={className}>{t('workshop.certainty.minimum', { value: minimum })}</p>
      )}
      {reading.historyGap && <p className={className}>{t('workshop.certainty.historyGap')}</p>}
      {reading.missingReadings > 0 && (
        <p className={className}>{t('workshop.certainty.missingReadings', { count: reading.missingReadings })}</p>
      )}
      {reading.conflict && <p className={`${className ?? ''} ${open}`}>{t('workshop.certainty.conflict')}</p>}
      {reading.provisional && <p className={`${className ?? ''} ${open}`}>{t('workshop.certainty.provisional')}</p>}
    </>
  )
}
