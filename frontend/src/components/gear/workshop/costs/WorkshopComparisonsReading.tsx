import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, ComparisonMetric } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { CertaintyNotes } from '../CertaintyNotes'
import { formatWorkshopReading } from '../format'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { LoadFailed, Loading } from '../readState'

/** A counted value with the reason why it is not exact; an estimate also states what is proven. */
export function ComparisonReading({ metric, reading }: { metric: WorkshopMetric; reading?: ComparisonMetric }) {
  const units = useUnitFormatters()
  return (
    <>
      {formatWorkshopReading(metric, reading, units)}
      {reading && (
        <CertaintyNotes
          reading={reading}
          minimum={formatUsageMetric(metric, reading.minimum, units)}
          className="text-xs text-neutral-600 dark:text-neutral-400"
        />
      )}
    </>
  )
}

/** What a comparison says while there is no result to show. */
export function ComparisonState({ query }: { query: { data?: unknown; isFetching: boolean; isError: boolean } }) {
  const { t } = useTranslation()
  if (query.isError) return <LoadFailed />
  if (query.data || !query.isFetching) return null
  return <Loading text={t('common.loading')} />
}
