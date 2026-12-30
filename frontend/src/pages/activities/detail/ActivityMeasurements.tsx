import { useQuery } from '@tanstack/react-query'
import type { Activity, ActivityJump, ActivitySet } from '@/api/types'
import {
  fetchActivitySensors,
  getZoneDistribution,
  fetchActivityLaps,
  fetchActivitySplits,
  fetchActivityLengths,
  fetchActivityClimbPro,
  fetchActivitySets,
  fetchActivityJumps,
} from '@/api/activities'
import type { useActivityValueCheck } from '@/hooks/useActivityValueCheck'
import { DerivedValuesNote } from '@/components/activity/DerivedValuesNote'
import { ActivityPartLoadError } from '@/components/activity/ActivityPartLoadError'
import { StrengthSetsTable } from '@/components/activity/StrengthSetsTable'
import { JumpSection } from '@/components/activity/JumpSection'
import { SensorList } from '@/components/activity/SensorList'
import ZoneDistributionChart from '@/components/activity/ZoneDistributionChart'
import LapTable from '@/components/LapTable'
import SplitTable from '@/components/SplitTable'
import SwimLengthTable from '@/components/SwimLengthTable'
import ClimbProChart from '@/components/ClimbProChart'

export function useActivityMeasurements(activity: Activity | undefined, activeActivityId: string) {
  const { data: sensors } = useQuery({
    queryKey: ['activity-sensors', activeActivityId],
    queryFn: () => fetchActivitySensors(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: zoneDistribution, isError: zonesError } = useQuery({
    queryKey: ['zone-distribution', activeActivityId],
    queryFn: () => getZoneDistribution(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: laps } = useQuery({
    queryKey: ['activity-laps', activeActivityId],
    queryFn: () => fetchActivityLaps(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: splitsData } = useQuery({
    queryKey: ['activity-splits', activeActivityId],
    queryFn: () => fetchActivitySplits(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: lengths } = useQuery({
    queryKey: ['activity-lengths', activeActivityId],
    queryFn: () => fetchActivityLengths(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: climbPro } = useQuery({
    queryKey: ['activity-climbpro', activeActivityId],
    queryFn: () => fetchActivityClimbPro(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: sets } = useQuery<ActivitySet[]>({
    queryKey: ['activity-sets', activeActivityId],
    queryFn: () => fetchActivitySets(activeActivityId!),
    enabled: !!activity && ['strength_training', 'training'].includes(activity.sport_type),
  })

  const { data: jumps } = useQuery<ActivityJump[]>({
    queryKey: ['activity-jumps', activeActivityId],
    queryFn: () => fetchActivityJumps(activeActivityId!),
    enabled: !!activity && (activity.jump_count ?? 0) > 0,
  })

  return { sensors, zoneDistribution, zonesError, laps, splitsData, lengths, climbPro, sets, jumps }
}

export function ActivityMeasurements({
  activity,
  measurements,
  speedMode,
  valueCheck,
}: {
  activity: Activity
  measurements: ReturnType<typeof useActivityMeasurements>
  speedMode: 'speed' | 'pace'
  valueCheck: ReturnType<typeof useActivityValueCheck>
}) {
  const { laps, splitsData, lengths, climbPro, sets, jumps } = measurements
  return (
    <>
      {/* Strength training sets */}
      {sets && sets.length > 0 && <StrengthSetsTable sets={sets} />}

      {/* Jumps */}
      {(activity.jump_count ?? 0) > 0 && <JumpSection jumpCount={activity.jump_count!} jumps={jumps} />}

      {/* Laps */}
      {laps && laps.length > 0 && (
        <>
          <DerivedValuesNote variant="laps" valueCheck={valueCheck} />
          <LapTable laps={laps} sportType={activity.sport_type} speedMode={speedMode} />
        </>
      )}

      {/* Splits (climbing first) */}
      {splitsData && splitsData.splits.length > 0 && activity.sport_type === 'rock_climbing' && (
        <>
          <DerivedValuesNote variant="laps" valueCheck={valueCheck} />
          <SplitTable
            splits={splitsData.splits}
            summaries={splitsData.summaries ?? []}
            sportType="rock_climbing"
            subType={activity.sub_type ?? undefined}
            activityId={activity.id}
          />
        </>
      )}

      {/* Lengths */}
      {lengths && lengths.length > 0 && <SwimLengthTable lengths={lengths} />}

      {/* Splits (all others) */}
      {splitsData && splitsData.splits.length > 0 && activity.sport_type !== 'rock_climbing' && (
        <>
          <DerivedValuesNote variant="laps" valueCheck={valueCheck} />
          <SplitTable
            splits={splitsData.splits}
            summaries={splitsData.summaries ?? []}
            sportType={activity.sport_type}
            activityId={activity.id}
          />
        </>
      )}

      {/* ClimbPro */}
      {climbPro && climbPro.length > 0 && <ClimbProChart events={climbPro} />}
    </>
  )
}

export function ActivitySensorMeasurements({
  measurements,
}: {
  measurements: ReturnType<typeof useActivityMeasurements>
}) {
  const { sensors, zoneDistribution, zonesError } = measurements
  return (
    <>
      {/* Zone distribution */}
      {zonesError && <ActivityPartLoadError part="zones" />}
      {zoneDistribution && (zoneDistribution.hr_zones.length > 0 || zoneDistribution.power_zones.length > 0) && (
        <ZoneDistributionChart distribution={zoneDistribution} />
      )}

      {/* Sensors */}
      {sensors && sensors.length > 0 && <SensorList sensors={sensors} />}
    </>
  )
}
