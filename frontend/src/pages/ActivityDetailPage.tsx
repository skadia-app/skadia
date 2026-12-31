import { ActivityPhotoDropOverlay, useActivityPhotoDrop } from './activities/detail/ActivityPhotoDrop'
import { useActivitySpeedMode, useActivityModuleVisibility } from './activities/detail/useActivityDetailPreferences'
import { ActivityMultisportDetail, useActivityMultisportDetail } from './activities/detail/ActivityMultisportDetail'
import {
  ActivitySportDetail,
  ActivityExtendedMetrics,
  useActivitySportDetail,
} from './activities/detail/ActivitySportDetail'
import {
  ActivityMeasurements,
  ActivitySensorMeasurements,
  useActivityMeasurements,
} from './activities/detail/ActivityMeasurements'
import { ActivityTrackDetail, ActivityTrackPiP, useActivityTrackDetail } from './activities/detail/ActivityTrackDetail'
import { invalidateAfterLiftChange } from '@/lib/activityEditInvalidation'
import { refetchWhileLoadPending } from '@/lib/trainingValues'
import { canonicalUuid } from '@/lib/uuid'
import { ACTIVITY_DETAIL_FRESH_MS, matchesRecording, matchingGroup } from '@/lib/recordingLabels'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useState, useEffect } from 'react'
import { useNavigate, useParams, Link } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchActivity, fetchActivityStreams } from '@/api/activities'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import { getWeatherSettings } from '@/api/settings'
import type { Activity } from '@/api/types'
import ActivityCharts, { type ZoomRange } from '@/components/ActivityCharts'
import GeoTagsList from '@/components/GeoTagsList'
import ActivityPhotoSection from '@/components/ActivityPhotoSection'
import ClimbsSection from '@/components/ClimbsSection'
import ErrorBoundary from '@/components/ErrorBoundary'
import IntervalSection from '@/components/IntervalSection'
import StopsSection from '@/components/StopsSection'
import EnrichmentStatusSection from '@/components/EnrichmentStatusSection'
import ActivitySegments from '@/components/ActivitySegments'
import DetectedLapsTable from '@/components/DetectedLapsTable'
import LiftSection from '@/components/LiftSection'
import LiftReviewModal from '@/components/lift/LiftReviewModal'
import { useLiftCandidates } from '@/components/lift/useLiftCandidates'
import { apiFetch } from '@/lib/auth'
import { throwOnApiResponse } from '@/api/client'
import { fetchActivityBestEfforts } from '@/api/bestEfforts'
import { ActivityPartLoadError } from '@/components/activity/ActivityPartLoadError'
import { ChartTabs } from '@/components/activity/ChartTabs'
import ActivityOverview from '@/components/activity/ActivityOverview'
import { CountingNote } from '@/components/activity/CountingNote'
import { DerivedValuesNote } from '@/components/activity/DerivedValuesNote'
import { isRecomputePolled, useActivityValueCheck, useValueCheckSettle } from '@/hooks/useActivityValueCheck'
import RouteSimilarityCard from '@/components/analytics/RouteSimilarityCard'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'

export function shouldRenderLiftSection(
  activity: Pick<Activity, 'lift_count' | 'lift_detection_osm_override' | 'lift_detection_heuristic_override'>,
  unreviewedCandidateCount: number,
  candidatesFailed = false,
): boolean {
  const detectionDisabledForActivity =
    activity.lift_detection_osm_override === false && activity.lift_detection_heuristic_override === false
  return (
    (activity.lift_count ?? 0) > 0 || unreviewedCandidateCount > 0 || detectionDisabledForActivity || candidatesFailed
  )
}

export default function ActivityDetailPage() {
  const { t } = useTranslation()
  // The address alone says which recording is shown, also after a switch between
  // the recordings of a group. A link to any of them works then.
  const activeActivityId = canonicalUuid(useParams<{ id: string }>().id!)
  const navigate = useNavigate()
  const [hoveredClimbRange, setHoveredClimbRange] = useState<{ startKm: number; endKm: number } | null>(null)
  const queryClient = useQueryClient()
  const { data: capabilities } = useCapabilities()
  const geoPOIAvailable = featureAvailable(capabilities, 'geo_poi_enrichment')
  const surfaceEnrichmentAvailable = featureAvailable(capabilities, 'surface_enrichment')
  const osmLiftSnapAvailable = featureAvailable(capabilities, 'osm_lift_snap')

  useEffect(() => {
    setHoveredClimbRange(null)
  }, [activeActivityId])

  const userId = useCurrentUserId()
  const { data: loadedActivity, isLoading } = useQuery({
    queryKey: ['activity', activeActivityId],
    queryFn: () => fetchActivity(activeActivityId!),
    enabled: !!activeActivityId,
    staleTime: ACTIVITY_DETAIL_FRESH_MS,
    // While the value check polls its light status, the end of that renews the detail.
    refetchInterval: query => !isRecomputePolled(queryClient, activeActivityId) && refetchWhileLoadPending(query),
  })

  const activity = matchesRecording(loadedActivity, activeActivityId, userId) ? loadedActivity : undefined

  const { data: weatherPrefs } = useQuery({
    queryKey: ['weatherSettings'],
    queryFn: getWeatherSettings,
    staleTime: Infinity,
  })
  const weatherDisplayFields = weatherPrefs?.display_fields

  const { data: streams, isLoading: streamsLoading } = useQuery({
    queryKey: ['activity-streams', activeActivityId],
    queryFn: () => fetchActivityStreams(activeActivityId!),
    enabled: !!activeActivityId,
    staleTime: 5 * 60 * 1000,
  })

  const trackDetail = useActivityTrackDetail(
    activity,
    activeActivityId,
    streams,
    geoPOIAvailable,
    surfaceEnrichmentAvailable,
  )

  const measurements = useActivityMeasurements(activity, activeActivityId)

  const multisportDetail = useActivityMultisportDetail(activity, activeActivityId, geoPOIAvailable)

  const sportDetail = useActivitySportDetail(activity, activeActivityId)

  // Lift candidates are needed for review modal trigger logic and for restoring
  // the review entry point after an activity-specific detection override.
  const { data: liftCandidates, errorUpdateCount: liftCandidateFailures } = useLiftCandidates(activeActivityId, {
    enabled: !!activity,
  })
  // Holds while a retry runs, too: the section asks again when it appears, and
  // following the momentary error state would take it away and bring it back for ever.
  const liftCandidatesFailed = liftCandidates === undefined && liftCandidateFailures > 0

  const unreviewedLiftCandidateCount = (liftCandidates ?? []).filter(c => !c.confirmed && !c.rejected_by_user).length

  const [reviewModalOpen, setReviewModalOpen] = useState(false)

  // Auto-open bulk-review modal on first mount when there are unreviewed lift candidates.
  useEffect(() => {
    if (activity?.lifts_acknowledged_at == null && unreviewedLiftCandidateCount > 0 && !reviewModalOpen) {
      setReviewModalOpen(true)
    }
    // Re-evaluate only when activity identity or ack timestamp changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activity?.id, activity?.lifts_acknowledged_at, unreviewedLiftCandidateCount])

  const { speedMode, handleSpeedModeChange } = useActivitySpeedMode(activity)

  const [hoverIndex, setHoverIndex] = useState<number | null>(null)
  const [zoomRange, setZoomRange] = useState<ZoomRange | null>(null)
  const { hiddenModules, effectiveHiddenModules, toggleModule } = useActivityModuleVisibility(
    activeActivityId,
    geoPOIAvailable,
    surfaceEnrichmentAvailable,
    osmLiftSnapAvailable,
  )

  const isDraggingPhotos = useActivityPhotoDrop(activeActivityId)

  const { data: loadedGroup } = useQuery({
    queryKey: ['recording-group', activity?.recording_group_id],
    queryFn: () => fetchRecordingGroup(activity!.recording_group_id!),
    enabled: !!activity?.recording_group_id,
    staleTime: 5 * 60 * 1000,
  })

  const recordingGroup = matchingGroup(activity, loadedGroup)

  // The value check lives in its own query (never read from the detail) and
  // is passed down; settle edges refresh everything computed from it. It comes
  // after the detail query, whose running read it waits for.
  const valueCheck = useActivityValueCheck(activeActivityId)
  useValueCheckSettle(activeActivityId, valueCheck, {
    groupId: recordingGroup?.id,
    memberIds: recordingGroup?.members.map(m => m.activity_id),
    parentId: activity?.parent_id,
  })

  const { data: bestEffortsData, isError: bestEffortsError } = useQuery({
    queryKey: ['activity-best-efforts', activeActivityId],
    queryFn: () => fetchActivityBestEfforts(activeActivityId!),
    enabled: !!activeActivityId,
    staleTime: 5 * 60 * 1000,
  })

  // Prefetch sibling activities so tab switches are instant
  useEffect(() => {
    if (!recordingGroup?.members) return
    for (const member of recordingGroup.members) {
      if (member.activity_id === activeActivityId) continue
      queryClient.prefetchQuery({
        queryKey: ['activity', member.activity_id],
        queryFn: () => fetchActivity(member.activity_id),
        staleTime: ACTIVITY_DETAIL_FRESH_MS,
      })
      queryClient.prefetchQuery({
        queryKey: ['activity-streams', member.activity_id],
        queryFn: () => fetchActivityStreams(member.activity_id),
        staleTime: 5 * 60 * 1000,
      })
    }
  }, [recordingGroup, activeActivityId, queryClient])

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('activityDetail.loading')}</div>
  }

  if (!activity) {
    return (
      <div className="flex flex-col items-center justify-center h-64 gap-4">
        <span className="text-neutral-400">{t('activityDetail.notFound')}</span>
        <Link to="/activities" className="text-sm text-accent-DEFAULT hover:text-accent-600">
          {t('activityDetail.backToList')}
        </Link>
      </div>
    )
  }

  return (
    <div className="space-y-6">
      {isDraggingPhotos && <ActivityPhotoDropOverlay />}

      {/* Back link */}
      <div className="flex items-center gap-4 flex-wrap">
        <Link
          to="/activities"
          className="inline-flex items-center gap-1 text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
        >
          <span>&#8592;</span> {t('activityDetail.allActivities')}
        </Link>
        {activity.parent_id && (
          <Link
            to={`/activities/${activity.parent_id}`}
            className="inline-flex items-center gap-1 text-sm text-accent-DEFAULT hover:text-accent-600 transition-colors"
          >
            <span>&#8599;</span> {t('activityDetail.multisportActivity')}
          </Link>
        )}
      </div>

      <ActivityOverview
        key={userId}
        activity={activity}
        streams={streams}
        recordingGroup={recordingGroup}
        valueCheck={valueCheck}
        activeActivityId={activeActivityId}
        onActiveActivityChange={nextId => {
          if (nextId !== activeActivityId) navigate(`/activities/${nextId}`, { replace: true })
        }}
        bestEfforts={bestEffortsData?.best_efforts ?? []}
        nearMisses={bestEffortsData?.near_misses ?? []}
        weatherDisplayFields={weatherDisplayFields}
      />

      <CountingNote activity={activity} />

      {bestEffortsError && <ActivityPartLoadError part="bestEfforts" />}

      {/* Description */}
      {activity.description && (
        <p className="text-sm text-neutral-600 dark:text-neutral-400 whitespace-pre-wrap leading-relaxed">
          {activity.description}
        </p>
      )}

      <ActivitySportDetail activity={activity} streams={streams} detail={sportDetail} />

      {activity.sport_type === 'multisport' && (
        <ActivityMultisportDetail activity={activity} detail={multisportDetail} />
      )}

      <ActivityExtendedMetrics activity={activity} />

      {/* Geo tags (not for multisport parents; enrichments are shown above in the multisport section) */}
      {activity.sport_type !== 'multisport' && (
        <GeoTagsList activityId={activity.id} hiddenModules={effectiveHiddenModules} enabled={geoPOIAvailable} />
      )}

      {activity.sport_type !== 'multisport' && (
        <ErrorBoundary resetKey={activity.id}>
          <ActivityTrackDetail
            activity={activity}
            streams={streams}
            streamsLoading={streamsLoading}
            hoverIndex={hoverIndex}
            zoomRange={zoomRange}
            hiddenModules={effectiveHiddenModules}
            detail={trackDetail}
          />
        </ErrorBoundary>
      )}

      {/* Photos */}
      <ActivityPhotoSection activityId={activity.id} />

      {/* Charts */}
      {streams && streams.length > 0 && (
        <>
          <DerivedValuesNote variant="charts" valueCheck={valueCheck} />
          <ErrorBoundary resetKey={activity.id}>
            <ChartTabs streams={streams}>
              {activeTab => (
                <ActivityCharts
                  streams={streams}
                  onHover={setHoverIndex}
                  onZoomChange={setZoomRange}
                  sunriseAt={activity.sunrise_at}
                  sunsetAt={activity.sunset_at}
                  defaultXMode={!activity.has_gps ? 'time' : 'distance'}
                  highlightRange={hoveredClimbRange}
                  speedMode={speedMode}
                  onSpeedModeChange={handleSpeedModeChange}
                  sportType={activity.sport_type}
                  activeTab={activeTab}
                  gearEvents={sportDetail.events}
                  activityId={activity.id}
                />
              )}
            </ChartTabs>
          </ErrorBoundary>
        </>
      )}

      <ActivityMeasurements
        activity={activity}
        measurements={measurements}
        speedMode={speedMode}
        valueCheck={valueCheck}
      />

      {/* Climbs (only meaningful for GPS activities) */}
      {activity.has_gps && !hiddenModules.has('ascents') && (
        <ClimbsSection key={activity.id} activity={activity} onClimbHover={setHoveredClimbRange} />
      )}

      {/* Interval training */}
      <IntervalSection activityId={activity.id} sportType={activity.sport_type} />

      {/* Lift rides */}
      {shouldRenderLiftSection(activity, unreviewedLiftCandidateCount, liftCandidatesFailed) ? (
        <LiftSection
          activity={activity}
          onToggleExclude={async v => {
            await throwOnApiResponse(
              apiFetch(`/api/v1/activities/${activity.id}`, {
                method: 'PATCH',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ exclude_lift_subtraction: v }),
              }),
            )
            invalidateAfterLiftChange(queryClient, activity.id)
          }}
          onOpenReview={() => setReviewModalOpen(true)}
        />
      ) : null}

      {/* Bulk lift-review modal — auto-opens when there are unreviewed lift candidates */}
      <LiftReviewModal
        open={reviewModalOpen}
        onClose={() => setReviewModalOpen(false)}
        activity={activity}
        candidates={liftCandidates ?? []}
        osmSnapAvailable={osmLiftSnapAvailable}
      />

      {/* Stops (not for multisport parents) */}
      {activity.sport_type !== 'multisport' && !effectiveHiddenModules.has('stops') && (
        <StopsSection activityId={activity.id} timezone={activity.timezone} />
      )}

      {/* Enrichment module status */}
      <EnrichmentStatusSection
        activityId={activity.id}
        enrichmentStatus={activity.enrichment_status}
        hiddenModules={effectiveHiddenModules}
        onToggleModule={toggleModule}
      />

      {/* Detected laps */}
      <DetectedLapsTable activityId={activity.id} sportType={activity.sport_type} />

      {/* Segments (only for GPS activities) */}
      {activity.has_gps && (
        <ActivitySegments activityId={activity.id} streams={streams} activitySportType={activity.sport_type} />
      )}

      {/* Similar routes (only for GPS activities) */}
      {activity.has_gps && <RouteSimilarityCard activityId={activity.id} />}

      <ActivitySensorMeasurements measurements={measurements} />

      {/* The small map only repeats the large one, which reports its own failure. */}
      <ErrorBoundary resetKey={activity.id} fallback={<></>}>
        <ActivityTrackPiP activity={activity} streams={streams} hoverIndex={hoverIndex} detail={trackDetail} />
      </ErrorBoundary>
    </div>
  )
}
