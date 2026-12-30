import { ActivityMetricCard } from './ActivityMetricCard'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { Activity, ActivityEvent, StreamPoint, Workout } from '@/api/types'
import { fetchDiveInfo, fetchActivityEvents } from '@/api/activities'
import { fetchWorkout } from '@/api/workouts'
import { getSegmentGroup, categoryForSport, normalizeSportTuple } from '@/lib/sportTaxonomy'
import { fmtNumber } from '@/lib/format'
import { ActivityPartLoadError } from '@/components/activity/ActivityPartLoadError'
import { RadarSummary } from '@/components/activity/RadarSummary'
import { RadarDensityChart } from '@/components/activity/RadarDensityChart'
import { RunningDynamicsStats } from '@/components/activity/RunningDynamicsStats'
import { DiveStats } from '@/components/activity/DiveStats'
import { DiveGasTable } from '@/components/activity/DiveGasTable'
import { WorkoutOverview } from '@/components/activity/WorkoutOverview'
import { BallSportStats } from '@/components/activity/BallSportStats'
import { HealthContextCards } from '@/components/activity/HealthContextCards'
import { RunningFormCard } from '@/components/RunningFormCard'

export function useActivitySportDetail(activity: Activity | undefined, activeActivityId: string) {
  const { data: diveInfo, isError: diveError } = useQuery({
    queryKey: ['dive-info', activeActivityId],
    queryFn: () => fetchDiveInfo(activeActivityId!),
    enabled: !!activeActivityId && activity?.sport_type === 'diving',
    staleTime: Infinity,
  })

  const { data: workout } = useQuery<Workout>({
    queryKey: ['workout', activity?.workout_id],
    queryFn: () => fetchWorkout(activity!.workout_id!),
    enabled: !!activity?.workout_id,
  })

  const { data: events } = useQuery<ActivityEvent[]>({
    queryKey: ['activity-events', activeActivityId],
    queryFn: () => fetchActivityEvents(activeActivityId!),
    enabled: !!activity && activity.has_gps && getSegmentGroup(activity.sport_type) === 'bike',
  })

  return { diveInfo, diveError, workout, events }
}

export function ActivitySportDetail({
  activity,
  streams,
  detail,
}: {
  activity: Activity
  streams: StreamPoint[] | undefined
  detail: ReturnType<typeof useActivitySportDetail>
}) {
  const { t } = useTranslation()
  const { diveInfo, diveError, workout, events } = detail
  return (
    <>
      {/* Radar Threats */}
      <RadarSummary events={events} />

      {/* Radar Vehicle Density Chart — only when radar stream data is present */}
      {streams?.some(s => s.radar_vehicle_count != null) && <RadarDensityChart streams={streams} />}

      {activity.sport_type !== 'multisport' &&
        getSegmentGroup(activity.sport_type) === 'foot' &&
        activity.avg_vertical_oscillation_mm != null && <RunningDynamicsStats activity={activity} />}
      {activity.sport_type === 'diving' && diveError && <ActivityPartLoadError part="diving" />}
      {activity.sport_type === 'diving' && <DiveStats activity={activity} diveInfo={diveInfo} />}
      {activity.sport_type === 'diving' && diveInfo && diveInfo.gases.length > 0 && (
        <DiveGasTable gases={diveInfo.gases} />
      )}

      {/* Workout visualization */}
      {workout && <WorkoutOverview workout={workout} />}

      {/* Ball sports metrics */}
      {categoryForSport(activity.sport_type).key === 'game' && <BallSportStats activity={activity} />}

      {/* Health context from the night before (sleep, HRV, resting HR) */}
      <HealthContextCards activityId={activity.id} timezone={activity.timezone} />

      {/* Suunto-specific metrics: Peak EPOC + Recovery Time */}
      {(activity.suunto_peak_epoc != null || activity.suunto_recovery_time_h != null) && (
        <div className="flex flex-wrap gap-3">
          {activity.suunto_peak_epoc != null && (
            <div className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-1">
              <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
                Peak EPOC
              </div>
              <div className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
                {fmtNumber(activity.suunto_peak_epoc, 1)}
              </div>
            </div>
          )}
          {activity.suunto_recovery_time_h != null && (
            <div className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-1">
              <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
                {t('activityDetail.recoveryTime')}
              </div>
              <div className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
                {Math.floor(activity.suunto_recovery_time_h)} h {Math.round((activity.suunto_recovery_time_h % 1) * 60)}{' '}
                min
              </div>
            </div>
          )}
        </div>
      )}

      {/* Running Form Card — Duty Factor, Vertical Ratio, GCT Asymmetry, Fatigue */}
      {normalizeSportTuple(activity.sport_type, activity.sub_type).sportType === 'running' &&
        (activity.running_form_tier ?? 0) >= 1 && <RunningFormCard activity={activity} />}
    </>
  )
}

export function ActivityExtendedMetrics({ activity }: { activity: Activity }) {
  const { t } = useTranslation()
  const { variability_index, efficiency_factor, aerobic_decoupling, workout_rpe, workout_feel } = activity
  if (
    [variability_index, efficiency_factor, aerobic_decoupling, workout_rpe, workout_feel].every(value => value == null)
  )
    return null

  return (
    <div className="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-5 gap-3">
      {variability_index != null && (
        <ActivityMetricCard label={t('activityDetail.variability')} title={t('activityDetail.titles.variability')}>
          {fmtNumber(variability_index, 2)}
        </ActivityMetricCard>
      )}
      {efficiency_factor != null && (
        <ActivityMetricCard
          label={t('activityDetail.efficiencyFactor')}
          title={t('activityDetail.titles.efficiencyFactor')}
        >
          {fmtNumber(efficiency_factor, 2)}
        </ActivityMetricCard>
      )}
      {aerobic_decoupling != null && (
        <ActivityMetricCard
          label={t('activityDetail.aerobicDecoupling')}
          title={t('activityDetail.titles.aerobicDecoupling')}
        >
          {fmtNumber(aerobic_decoupling, 1)}%
        </ActivityMetricCard>
      )}
      {workout_feel != null && (
        <ActivityMetricCard label={t('activityDetail.feel')} title={t('activityDetail.titles.feel')}>
          {(['😫', '😕', '😐', '🙂', '😄'] as const)[workout_feel] ?? workout_feel}
        </ActivityMetricCard>
      )}
      {workout_rpe != null && (
        <ActivityMetricCard
          label={t('activityDetail.rpe')}
          title={t('activityDetail.titles.rpe')}
          valueClass={
            workout_rpe <= 3
              ? 'text-green-600 dark:text-green-400'
              : workout_rpe <= 6
                ? 'text-yellow-600 dark:text-yellow-400'
                : workout_rpe <= 8
                  ? 'text-orange-600 dark:text-orange-400'
                  : 'text-red-600 dark:text-red-400'
          }
        >
          {workout_rpe}/10
        </ActivityMetricCard>
      )}
    </div>
  )
}
