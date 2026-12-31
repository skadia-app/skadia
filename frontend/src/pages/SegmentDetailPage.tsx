import { useState, type ReactNode } from 'react'
import { useParams, Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, Lock, Map as MapIcon, Pencil, RefreshCw, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { getMe } from '@/api/auth'
import { fetchSegment, deleteSegment, exportSegment, isImportedLift, type Segment } from '@/api/segments'
import { useModal } from '@/lib/modal'
import { useToast } from '@/lib/toast'
import { useSegmentRecalculation } from '@/hooks/useSegmentRecalculation'
import { useCapabilities } from '@/hooks/useCapabilities'
import { usePublishSegment } from '@/hooks/usePublishSegment'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { triggerBlobDownload } from '@/lib/utils'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import { SegmentMinimap } from '@/components/SegmentDetail/SegmentMinimap'
import { OwnTimesList } from '@/components/SegmentDetail/OwnTimesList'
import { SegmentLeaderboard } from '@/components/SegmentDetail/SegmentLeaderboard'
import { SegmentLoadError } from '@/components/SegmentDetail/SegmentLoadError'
import { SegmentPerformanceChart } from '@/components/SegmentDetail/SegmentPerformanceChart'
import { SegmentPerformanceFilters } from '@/components/SegmentDetail/SegmentPerformanceFilters'
import { SegmentResultTabs } from '@/components/SegmentDetail/SegmentResultTabs'
import { ZoneHiddenNotice } from '@/components/SegmentDetail/ZoneHiddenNotice'
import { FavoriteButton } from '@/components/SegmentDetail/FavoriteButton'
import { useSegmentVersionHistory } from '@/components/SegmentDetail/useSegmentVersionHistory'
import { SegmentVersionsSection } from '@/components/SegmentDetail/SegmentVersionsSection'
import TargetOverlayTabs from '@/components/target-overlays/TargetOverlayTabs'
import { CourseEditor } from '@/components/segment-editor/CourseEditor'
import SegmentEditModal from '@/components/SegmentEditModal'
import DifficultyBadge from '@/components/DifficultyBadge'
import DateRangePicker from '@/components/DateRangePicker'
import { Spinner } from '@/components/ui/Spinner'
import { FASTEST_FIRST, type SegmentSort } from '@/lib/segmentSort'
import { activeSegmentTab, SEGMENT_TAB_PARAM, type SegmentTab, segmentTabs } from '@/lib/segmentTabs'
import {
  segmentPeriodsQuery,
  useSegmentPerformances,
  type UseSegmentPerformancesResult,
} from '@/hooks/useSegmentPerformances'

const SPORT_GROUPS = ['bike', 'foot', 'swim', 'ski', 'paddle', 'generic'] as const
const SEGMENT_TYPES = ['standard', 'trail', 'lap', 'lift', 'wintersport', 'wassersport'] as const
const CLIMB_TYPES = ['standard', 'bergauf', 'bergab'] as const

function segmentSportGroupLabelKey(value: string): string {
  return SPORT_GROUPS.includes(value as (typeof SPORT_GROUPS)[number])
    ? `segmentDetail.sportGroups.${value}`
    : 'segmentDetail.sportGroups.unknown'
}

function segmentTypeLabelKey(value: string): string {
  return SEGMENT_TYPES.includes(value as (typeof SEGMENT_TYPES)[number])
    ? `segmentDetail.types.${value}`
    : 'segmentDetail.types.unknown'
}

function climbTypeLabelKey(value: string): string {
  return CLIMB_TYPES.includes(value as (typeof CLIMB_TYPES)[number])
    ? `segmentDetail.climbTypes.${value}`
    : 'segmentDetail.climbTypes.unknown'
}

export default function SegmentDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const { t } = useTranslation()
  const { formatDistance, formatElevation } = useUnitFormatters()
  const [course, setCourse] = useState<Segment | null>(null)
  const [showEdit, setShowEdit] = useState<'all' | 'visibility' | null>(null)
  const [dateFrom, setDateFrom] = useState<string | undefined>(undefined)
  const [dateTo, setDateTo] = useState<string | undefined>(undefined)

  const queryClient = useQueryClient()
  const { openModal } = useModal()
  const { addToast } = useToast()
  const { data: capabilities } = useCapabilities()
  const segmentRecomputeAvailable = featureAvailable(capabilities, 'segment_recompute')
  const segmentPublishAvailable = featureAvailable(capabilities, 'segment_publish')

  const { data: me, isPending: waitingForViewer } = useQuery({
    queryKey: ['me'],
    queryFn: getMe,
    staleTime: 60_000,
  })

  const { askToPublish, canPublish, isPublishing } = usePublishSegment()

  const deleteMut = useMutation({
    mutationFn: () => deleteSegment(id!),
    onSuccess: () => {
      invalidateSegmentResults(queryClient)
      navigate('/segments')
    },
    onError: () => addToast({ type: 'error', title: t('segmentDetail.toasts.deleteFailed'), duration: 0 }),
  })

  const recalculation = useSegmentRecalculation(me?.user_id)
  const ownRun = recalculation.hasOwnRun(id)
  const isRecomputing = recalculation.isRecomputing(id)

  const handleExport = async (format: 'gpx' | 'geojson') => {
    try {
      const ext = format === 'gpx' ? '.gpx' : '.geojson'
      const { blob, filename } = await exportSegment(id!, format)
      triggerBlobDownload(blob, filename ?? `segment${ext}`)
    } catch (err) {
      console.error('Segment export failed', err)
      addToast({
        type: 'error',
        title: t('segmentDetail.toasts.exportFailedTitle'),
        message: t('segmentDetail.toasts.exportFailedMessage'),
        duration: 0,
      })
    }
  }

  // #1a fix: include_geojson=true so SegmentMinimap receives track_geojson
  const { data: segment, isLoading } = useQuery({
    queryKey: ['segment', id, 'geojson-controls-overlay-summary'],
    queryFn: () => fetchSegment(id!, { includeGeoJSON: true, includeControls: true, includeOverlaySummary: true }),
    enabled: !!id,
  })

  const history = useSegmentVersionHistory(waitingForViewer ? undefined : segment, me?.user_id, me?.is_admin)
  const perfState = useSegmentPerformances({
    segmentId: waitingForViewer ? '' : (segment?.id ?? ''),
    viewerId: me?.user_id,
    segment,
    dateFrom,
    dateTo,
  })

  if (isLoading)
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('segmentDetail.loading')}</div>
  if (!segment) return <div className="p-6 text-neutral-400">{t('segmentDetail.notFound')}</div>
  const segmentPermissions = new Set(segment.effective_permissions ?? [])
  const canManageSegment = me?.user_id === segment.created_by || me?.is_admin

  return (
    <div className="flex flex-col gap-6">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Link
          to="/segments"
          className="flex items-center gap-2 text-sm text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300"
        >
          <ArrowLeft size={16} /> {t('navigation.segments')}
        </Link>
        <div className="flex flex-wrap items-center gap-2">
          {/* #2 fix: only DateRangePicker here — ActivityFilters removed */}
          <DateRangePicker
            dateFrom={dateFrom ?? ''}
            dateTo={dateTo ?? ''}
            onChange={(from, to) => {
              setDateFrom(from || undefined)
              setDateTo(to || undefined)
            }}
          />
          {!isImportedLift(segment) && canManageSegment && (
            <button
              onClick={() => setShowEdit('all')}
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              <Pencil size={14} /> {t('segmentDetail.actions.edit')}
            </button>
          )}
          {segment.course_editable && me?.user_id === segment.created_by && (
            <button
              type="button"
              onClick={() => setCourse(segment)}
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              <MapIcon size={14} /> {t('segmentEditor.titles.course')}
            </button>
          )}
          {segmentRecomputeAvailable && !isImportedLift(segment) && (
            <button
              onClick={() => {
                if (!isRecomputing) recalculation.start(segment.id)
              }}
              disabled={isRecomputing}
              className={`flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${
                isRecomputing
                  ? 'border-accent-DEFAULT text-accent-DEFAULT bg-accent-100 dark:bg-accent-100/20'
                  : 'border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800'
              }`}
              title={t('segmentDetail.actions.recomputeTitle')}
            >
              <RefreshCw size={14} className={isRecomputing ? 'animate-spin' : ''} />{' '}
              {isRecomputing ? t('segmentDetail.actions.recomputing') : t('segmentDetail.actions.recompute')}
            </button>
          )}
          {/* Without a version valid today there is no line to export. */}
          {segment.track_geojson && (
            <>
              <button
                onClick={() => handleExport('gpx')}
                className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
              >
                {t('segmentDetail.actions.exportAs', { format: 'GPX' })}
              </button>
              <button
                onClick={() => handleExport('geojson')}
                className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
              >
                {t('segmentDetail.actions.exportAs', { format: 'GeoJSON' })}
              </button>
            </>
          )}
          <button
            onClick={() => navigate('/map', { state: { activateSegmentsOverlay: true } })}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
          >
            <MapIcon size={14} /> {t('segmentDetail.actions.openMap')}
          </button>
          {segmentPublishAvailable && segment.visibility !== 'public' && canPublish(segment) && (
            <button
              onClick={() => askToPublish(segment)}
              disabled={isPublishing}
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-amber-400 text-amber-600 dark:text-amber-400 hover:bg-amber-50 dark:hover:bg-amber-900/20 cursor-pointer transition-colors disabled:opacity-50"
            >
              {t('segmentDetail.actions.publish')}
            </button>
          )}

          {/* Delete: visible for creator or admin, not for OSM lift segments */}
          {!isImportedLift(segment) && canManageSegment && (
            <button
              onClick={() =>
                openModal({
                  title: t('segmentDetail.modals.deleteTitle'),
                  message: t('segmentDetail.modals.deleteMessage'),
                  buttons: [
                    { label: t('common.cancel'), variant: 'default', onClick: () => {} },
                    {
                      label: t('segmentDetail.actions.delete'),
                      variant: 'destructive',
                      onClick: () => deleteMut.mutate(),
                    },
                  ],
                })
              }
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-red-500 hover:bg-red-50 dark:hover:bg-red-900/20 cursor-pointer transition-colors"
            >
              <Trash2 className="w-3.5 h-3.5" />
              {t('segmentDetail.actions.delete')}
            </button>
          )}
          <FavoriteButton segmentId={id!} />
        </div>
      </div>

      {segment.zone_hidden_at && (
        <ZoneHiddenNotice segmentId={segment.id} state={segment.state} onShare={() => setShowEdit('visibility')} />
      )}

      {/* Title + Metadata */}
      <div>
        <div className="flex items-center gap-3 mb-2">
          <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{segment.name}</h1>
          {segment.course_kind !== 'checkpoint_sequence' && ['trail', 'wintersport'].includes(segment.segment_type) && (
            <DifficultyBadge
              sac={segment.segment_type_meta?.sac_scale as string}
              mtb={segment.segment_type_meta?.mtb_scale as string}
              color={segment.segment_type_meta?.difficulty_color as string}
            />
          )}
        </div>
        <div className="flex flex-wrap gap-3 text-sm text-neutral-500 dark:text-neutral-400">
          <span className="px-2 py-0.5 rounded-full bg-neutral-100 dark:bg-neutral-800">
            {t(segmentSportGroupLabelKey(segment.sport_group))}
          </span>
          {segment.course_kind === 'checkpoint_sequence' ? (
            <span className="px-2 py-0.5 rounded-full bg-neutral-100 dark:bg-neutral-800">
              {t('segmentDetail.metadata.checkpointCourse')}
            </span>
          ) : (
            segment.segment_type !== 'standard' && (
              <span className="px-2 py-0.5 rounded-full bg-neutral-100 dark:bg-neutral-800">
                {t(segmentTypeLabelKey(segment.segment_type))}
              </span>
            )
          )}
          {segment.distance_m != null && <span>{formatDistance(segment.distance_m)}</span>}
          {segment.elevation_gain_m != null && segment.elevation_gain_m > 0 && (
            <span>+{formatElevation(segment.elevation_gain_m)}</span>
          )}
          {segment.segment_type !== 'lift' && segment.climb_type && segment.climb_type !== 'standard' && (
            <span>{t(climbTypeLabelKey(segment.climb_type))}</span>
          )}
        </div>
        {/* Effort count stats */}
        <div className="flex flex-wrap gap-x-4 gap-y-1 mt-2 text-xs text-neutral-500 dark:text-neutral-400">
          <span>{t('segmentDetail.stats.efforts', { count: segment.effort_count })}</span>
          {segment.ridden_count > 0 && (
            <span>· {t('segmentDetail.stats.ownEfforts', { count: segment.ridden_count })}</span>
          )}
          {segment.athlete_count > 0 && (
            <span>· {t('segmentDetail.stats.athletes', { count: segment.athlete_count })}</span>
          )}
          {segment.visibility === 'private' && (
            <span className="flex items-center gap-1 text-neutral-400">
              <Lock className="w-3 h-3" />
              {t('segmentDetail.metadata.private')}
            </span>
          )}
        </div>
        {segment.overlay_summary && (
          <div className="mt-3 flex flex-wrap gap-2 text-xs text-neutral-500 dark:text-neutral-400">
            {segment.overlay_summary.public_open_report_count > 0 && (
              <span className="rounded-md bg-neutral-100 px-2 py-1 dark:bg-neutral-800">
                {t('segmentDetail.overlay.openReports', { count: segment.overlay_summary.public_open_report_count })}
              </span>
            )}
            {segment.overlay_summary.current_condition_state && (
              <span className="rounded-md bg-neutral-100 px-2 py-1 dark:bg-neutral-800">
                {t('segmentDetail.overlay.condition', { state: segment.overlay_summary.current_condition_state })}
              </span>
            )}
            {segment.overlay_summary.public_comment_count > 0 && (
              <span className="rounded-md bg-neutral-100 px-2 py-1 dark:bg-neutral-800">
                {t('segmentDetail.overlay.comments', { count: segment.overlay_summary.public_comment_count })}
              </span>
            )}
          </div>
        )}
        {segment.course_kind === 'checkpoint_sequence' && segment.control_summary && (
          <div className="mt-2 flex flex-wrap gap-2 text-xs text-neutral-500 dark:text-neutral-400">
            <span className="px-2 py-0.5 rounded-full bg-neutral-100 dark:bg-neutral-800">
              {t('segmentDetail.controls.checkpoints', { count: segment.control_summary.control_count })}
            </span>
            {segment.controls && segment.controls.length > 0 && (
              <span className="px-2 py-0.5 rounded-full bg-neutral-100 dark:bg-neutral-800">
                {segment.controls
                  .map((control, index) =>
                    control.role === 'start'
                      ? t('segmentDetail.controls.start')
                      : control.role === 'finish'
                        ? t('segmentDetail.controls.finish')
                        : String(index + 1),
                  )
                  .join(' -> ')}
              </span>
            )}
          </div>
        )}
        {segment.description && (
          <p className="mt-2 text-sm text-neutral-600 dark:text-neutral-400">{segment.description}</p>
        )}
      </div>

      <SegmentResults
        minimap={<SegmentMinimap segment={segment} overlay={history.overlay} onHide={history.hide} />}
        segment={segment}
        viewerId={me?.user_id}
        waitingForViewer={waitingForViewer}
        perfState={perfState}
        ownRun={ownRun}
        dateFiltered={!!(dateFrom || dateTo)}
      />

      <SegmentVersionsSection segment={segment} history={history} ownRun={ownRun} />

      <TargetOverlayTabs
        subjectKind="course"
        subjectId={segment.id}
        canWrite={Boolean(me)}
        canManageReports={Boolean(
          me?.is_admin || me?.user_id === segment.created_by || segmentPermissions.has('manage_reports'),
        )}
      />

      {/* Edit Modal */}
      {course && course.id === segment.id && <CourseEditor segment={course} onClose={() => setCourse(null)} />}
      {showEdit && (
        <SegmentEditModal
          segment={segment}
          focusVisibility={showEdit === 'visibility'}
          onClose={() => {
            setShowEdit(null)
            queryClient.invalidateQueries({ queryKey: ['segment', id] })
          }}
        />
      )}
    </div>
  )
}

function SegmentResults({
  minimap,
  segment,
  viewerId,
  waitingForViewer,
  perfState,
  ownRun,
  dateFiltered,
}: {
  minimap: ReactNode
  segment: Segment
  viewerId?: string
  waitingForViewer: boolean
  perfState: UseSegmentPerformancesResult
  ownRun: boolean
  dateFiltered: boolean
}) {
  const { t } = useTranslation()
  const [sort, setSort] = useState<SegmentSort>(FASTEST_FIRST)
  const { selectedSport, selectedDirection, hasOwnTimes, isOutdated } = perfState
  const [search, setSearch] = useSearchParams()
  const tabs = segmentTabs(segment, !!viewerId)
  const tab = waitingForViewer ? undefined : activeSegmentTab(tabs, search.get(SEGMENT_TAB_PARAM), hasOwnTimes)
  const selectTab = (next: SegmentTab) =>
    setSearch(
      previous => {
        const params = new URLSearchParams(previous)
        params.set(SEGMENT_TAB_PARAM, next)
        return params
      },
      { replace: true, preventScrollReset: true },
    )
  const versions = useQuery({
    ...segmentPeriodsQuery(segment.id, viewerId),
    enabled: !waitingForViewer && tabs.includes('leaderboard'),
  })
  // Results of the period chosen before stay until the new ones are here, but must not pass for them.
  const outdated = isOutdated ? 'opacity-50 transition-opacity' : 'transition-opacity'
  return (
    <>
      {ownRun && (
        <p role="status" className="text-sm text-neutral-600 dark:text-neutral-300">
          {t('segmentDetail.comparison.recalculating')}
        </p>
      )}

      {/* Shared sport & direction selection for the own times and the performance chart */}
      {!perfState.isLoading && (
        <SegmentPerformanceFilters
          segment={segment}
          sportOptions={perfState.sportOptions}
          selectedSport={selectedSport}
          onSelectSport={perfState.selectSport}
          directionOptions={perfState.directionOptions}
          selectedDirection={selectedDirection}
          onSelectDirection={perfState.selectDirection}
        />
      )}

      {perfState.isError ? (
        <SegmentLoadError
          message={t('segmentDetail.ownTimes.failed')}
          onRetry={perfState.refetch}
          busy={perfState.isFetching}
        />
      ) : (
        isOutdated && (
          <p role="status" className="flex items-center gap-2 text-sm text-neutral-600 dark:text-neutral-300">
            <Spinner />
            {t('segmentDetail.ownTimes.outdated')}
          </p>
        )
      )}

      {/* Minimap + Performance Chart */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        {minimap}
        {hasOwnTimes && perfState.hasResults && (
          <div className={`min-w-0 ${outdated}`} aria-busy={isOutdated}>
            <SegmentPerformanceChart
              performances={perfState.visiblePerformances}
              versionChanges={perfState.versionChanges}
              versionStarts={perfState.versionStarts}
              dateFiltered={dateFiltered}
            />
          </div>
        )}
      </div>

      {tab && (
        <SegmentResultTabs tabs={tabs} active={tab} onSelect={selectTab}>
          {tab === 'mine' ? (
            <div className={outdated} aria-busy={isOutdated}>
              <OwnTimesList
                key={`${segment.id}/${selectedSport}/${selectedDirection}`}
                times={perfState.hasResults ? perfState.visiblePerformances : undefined}
                hasOwnTimes={!!hasOwnTimes}
                hasRanking={!isImportedLift(segment)}
                sort={sort}
                onSort={setSort}
                isLoading={perfState.isLoading}
              />
            </div>
          ) : (
            <SegmentLeaderboard
              segment={segment}
              viewerId={viewerId}
              versions={versions}
              onShowOwnTimes={(sport, direction) => {
                perfState.selectRides(sport, direction)
                selectTab('mine')
              }}
            />
          )}
        </SegmentResultTabs>
      )}
    </>
  )
}
