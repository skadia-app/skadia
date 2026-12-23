import { useTranslation } from 'react-i18next'
import type { Activity, RecordingGroup, StreamPoint } from '@/api/types'
import type { BestEffortRanked, NearMiss } from '@/api/bestEfforts'
import type { ValueCheck } from '@/api/valueCheck'
import ActivityActionBar from '@/components/activity/ActivityActionBar'
import ActivityContextCard from '@/components/activity/ActivityContextCard'
import ActivitySourceTabs from '@/components/activity/ActivitySourceTabs'
import { DataCorrectionsDialog } from '@/components/activity/DataCorrectionsDialog'
import { StatsGrid } from '@/components/activity/StatsGrid'
import { ValueReviewPartsHint } from '@/components/activity/ValueReviewPartsHint'
import { ValueReviewSummary } from '@/components/activity/ValueReviewSummary'
import { useValueCheckPolling } from '@/hooks/useActivityValueCheck'
import { useValueReviewDialog } from '@/hooks/useValueReviewDialog'

interface ActivityOverviewProps {
  activity: Activity
  /** The recording of the activity, once loaded. */
  streams?: StreamPoint[]
  recordingGroup?: RecordingGroup | null
  /** From useActivityValueCheck; null for a multisport parent. */
  valueCheck?: ValueCheck | null
  activeActivityId?: string
  onActiveActivityChange?: (activityId: string) => void
  bestEfforts: BestEffortRanked[]
  nearMisses: NearMiss[]
  weatherDisplayFields?: string[]
}

export default function ActivityOverview({
  activity,
  streams,
  recordingGroup,
  valueCheck,
  activeActivityId,
  onActiveActivityChange,
  bestEfforts,
  nearMisses,
  weatherDisplayFields,
}: ActivityOverviewProps) {
  const { t } = useTranslation()
  const valueDialog = useValueReviewDialog()
  const polling = useValueCheckPolling(activity.id)
  const sourceCount = recordingGroup?.members.length ?? 1
  const subtitle =
    sourceCount > 1
      ? t('activityDetail.overview.groupedSources', { count: sourceCount })
      : t('activityDetail.overview.singleActivity')

  return (
    <section className="grid gap-4 lg:grid-cols-[290px_minmax(0,1fr)]">
      <ActivityContextCard
        activity={activity}
        bestEfforts={bestEfforts}
        nearMisses={nearMisses}
        weatherDisplayFields={weatherDisplayFields}
      />
      <div className="rounded-lg border border-neutral-200 bg-white p-4 dark:border-neutral-800 dark:bg-neutral-900">
        <div className="mb-4 flex flex-col gap-3 md:flex-row md:items-start md:justify-between">
          <div>
            <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('activityDetail.overview.metrics')}
            </h2>
            <p className="text-sm text-neutral-500 dark:text-neutral-400">{subtitle}</p>
            {/* One line for open findings; reasons and actions are in the value corrections dialog. */}
            {valueCheck && <ValueReviewSummary valueCheck={valueCheck} onOpen={valueDialog.open} polling={polling} />}
          </div>
          <ActivityActionBar
            activity={activity}
            onOpenValueSources={valueCheck ? () => valueDialog.open(null) : undefined}
          />
        </div>

        <ActivitySourceTabs
          recordingGroup={recordingGroup}
          activeActivityId={activeActivityId ?? activity.id}
          onActiveActivityChange={onActiveActivityChange}
        />

        {activity.sport_type !== 'multisport' && (
          <div className="mt-3">
            <StatsGrid
              activity={activity}
              streams={streams}
              variant="overview"
              valueCheck={valueCheck}
              onOpenValueReview={valueCheck ? valueDialog.open : undefined}
            />
          </div>
        )}

        {/* Open items on parts hidden under this activity are on the parts' pages. */}
        <ValueReviewPartsHint
          activityId={activeActivityId ?? activity.id}
          recordingGroup={recordingGroup}
          onActiveActivityChange={onActiveActivityChange}
        />
      </div>
      {valueCheck && valueDialog.request && (
        <DataCorrectionsDialog
          activity={activity}
          valueCheck={valueCheck}
          recordingGroup={recordingGroup}
          metric={valueDialog.request.metric}
          onClose={valueDialog.close}
        />
      )}
    </section>
  )
}
