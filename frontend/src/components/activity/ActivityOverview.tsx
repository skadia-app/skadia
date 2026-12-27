import { FusionChoices } from '@/components/activity/FusionChoices'
import { useRecordingOrigins } from '@/hooks/useRecordingOrigins'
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
import { recordingLabels } from '@/lib/recordingLabels'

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
  const { context, origins, subtitle, choices } = useRecordingOrigins(
    activity,
    recordingGroup,
    valueCheck,
    activeActivityId ?? activity.id,
  )

  // The page validates membership and ownership. Keep these names selectable
  // during a refresh without using cached members as evidence for a source.
  const navigation =
    recordingGroup && !context.hasCurrentGroup
      ? { ...context, members: recordingGroup.members, labels: recordingLabels(t, recordingGroup.members, activity) }
      : context

  return (
    <section className="grid gap-4 lg:grid-cols-[290px_minmax(0,1fr)]">
      <ActivityContextCard
        activity={activity}
        bestEfforts={bestEfforts}
        nearMisses={nearMisses}
        weatherDisplayFields={weatherDisplayFields}
      />
      <div className="min-w-0 rounded-lg border border-neutral-200 bg-white p-4 dark:border-neutral-800 dark:bg-neutral-900">
        <div className="mb-4 flex flex-col gap-3 md:flex-row md:items-start md:justify-between">
          <div className="min-w-0">
            <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('activityDetail.overview.metrics')}
            </h2>
            {subtitle && <p className="wrap-anywhere text-sm text-neutral-500 dark:text-neutral-400">{subtitle}</p>}
            {/* One line for open findings; reasons and actions are in the value corrections dialog. */}
            {valueCheck && <ValueReviewSummary valueCheck={valueCheck} onOpen={valueDialog.open} polling={polling} />}
          </div>
          <ActivityActionBar
            key={activity.id}
            activity={activity}
            onOpenValueSources={valueCheck ? () => valueDialog.open(null) : undefined}
          />
        </div>

        <ActivitySourceTabs
          labels={navigation.labels}
          recordingGroup={recordingGroup}
          activeActivityId={activeActivityId ?? activity.id}
          onActiveActivityChange={onActiveActivityChange}
        />

        {context.fused && <FusionChoices choices={choices} labels={context.labels} />}

        {activity.sport_type !== 'multisport' && (
          <div className="mt-3">
            <StatsGrid
              activity={activity}
              streams={streams}
              variant="overview"
              origins={origins}
              valueCheck={valueCheck}
              onOpenValueReview={valueCheck ? valueDialog.open : undefined}
            />
          </div>
        )}

        {/* Open items on parts hidden under this activity are on the parts' pages. */}
        <ValueReviewPartsHint
          labels={navigation.labels}
          activityId={activeActivityId ?? activity.id}
          recordingGroup={recordingGroup}
          onActiveActivityChange={onActiveActivityChange}
        />
      </div>
      {valueCheck && valueDialog.request && (
        <DataCorrectionsDialog
          key={activity.id}
          recordings={navigation}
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
