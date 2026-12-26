import type { RecordingContext } from '@/lib/valueCheckOrigins'
import { X } from 'lucide-react'
import { useEffect, useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { Activity, RecordingGroup } from '@/api/types'
import type { ValueCheck, ValueMetricName } from '@/api/valueCheck'
import { DataCorrectionsSection } from '@/components/activity/DataCorrections'
import { ModalShell } from '@/components/ui/ModalShell'
import { valueReviewGroupId } from '@/lib/valueReview'

interface DataCorrectionsDialogProps {
  recordings: RecordingContext
  activity: Activity
  valueCheck: ValueCheck
  recordingGroup?: RecordingGroup | null
  /** Metric to start at: its group is scrolled into view and focused. */
  metric?: ValueMetricName | null
  onClose: () => void
}

/**
 * Value corrections of an activity's distance, elevation and moving time, in
 * the frame of the quick edit dialog. Opened from the metrics' menu, the
 * markers at the metric tiles and the summary line below the metrics heading.
 */
export function DataCorrectionsDialog({
  recordings,
  activity,
  valueCheck,
  recordingGroup,
  metric,
  onClose,
}: DataCorrectionsDialogProps) {
  const { t } = useTranslation()
  const titleId = useId()

  // The dialog shell focuses its first control when it mounts; move on to the
  // asked-for metric once that has happened.
  useEffect(() => {
    if (!metric) return
    const timer = setTimeout(() => {
      const group = document.getElementById(valueReviewGroupId(metric))
      if (!group) return
      // jsdom has no scrollIntoView.
      group.scrollIntoView?.({ block: 'start' })
      group.focus({ preventScroll: true })
    }, 0)
    return () => clearTimeout(timer)
  }, [metric])

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-6xl"
      className="max-h-[92vh] w-[calc(100vw-2rem)] overflow-y-auto"
      ariaLabelledBy={titleId}
    >
      <div className="space-y-5">
        <div className="flex items-start justify-between gap-4">
          <div className="min-w-0">
            <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('valueCheck.dialog.title')}
            </h2>
            <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">{t('valueCheck.dialog.description')}</p>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg p-1.5 text-neutral-400 hover:bg-neutral-100 hover:text-neutral-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:hover:bg-neutral-800 dark:hover:text-neutral-200"
            aria-label={t('common.close')}
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>
        <DataCorrectionsSection
          recordings={recordings}
          activity={activity}
          valueCheck={valueCheck}
          recordingGroup={recordingGroup}
        />
      </div>
    </ModalShell>
  )
}
