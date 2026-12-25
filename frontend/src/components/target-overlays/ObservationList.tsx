import { Activity } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { TargetActivityObservation } from '@/api/targetOverlays'
import { observationTypeLabel } from '@/components/target-objects/targetLabels'
import { fmtDateTimeMedium } from '@/lib/format'

export default function ObservationList({
  observations,
  loading,
}: {
  observations: TargetActivityObservation[]
  loading?: boolean
}) {
  const { i18n, t } = useTranslation()
  if (loading) {
    return (
      <p className="py-4 text-sm text-neutral-500 dark:text-neutral-400">{t('targetOverlays.observations.loading')}</p>
    )
  }

  if (observations.length === 0) {
    return (
      <p className="py-4 text-sm text-neutral-500 dark:text-neutral-400">{t('targetOverlays.observations.empty')}</p>
    )
  }

  return (
    <div className="divide-y divide-neutral-200 dark:divide-neutral-800">
      {observations.map(observation => (
        <div key={observation.id} className="flex items-start gap-3 py-3">
          <span className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-md bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300">
            <Activity size={16} />
          </span>
          <div className="min-w-0">
            <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {observationTypeLabel(observation.observation_type, t)}
            </p>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              {fmtDateTimeMedium(observation.occurred_at, undefined, i18n.language)}
            </p>
          </div>
        </div>
      ))}
    </div>
  )
}
