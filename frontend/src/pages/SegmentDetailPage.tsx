import { useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getMe } from '@/api/auth'
import { fetchSegment, isImportedLift, type Segment } from '@/api/segments'
import { SegmentStanding } from '@/components/SegmentDetail/SegmentStanding'
import { SegmentMinimap } from '@/components/SegmentDetail/SegmentMinimap'
import { EmptyTimes } from '@/components/SegmentDetail/EmptyTimes'
import { OwnTimesList } from '@/components/SegmentDetail/OwnTimesList'
import { SegmentLeaderboard } from '@/components/SegmentDetail/SegmentLeaderboard'
import { SegmentLoadError } from '@/components/SegmentDetail/SegmentLoadError'
import { SegmentPerformanceChart } from '@/components/SegmentDetail/SegmentPerformanceChart'
import { SegmentResultTabs } from '@/components/SegmentDetail/SegmentResultTabs'
import { SelectionBar } from '@/components/SegmentDetail/SelectionBar'
import { SegmentHeader, SegmentTopBar } from '@/components/SegmentDetail/SegmentHeader'
import { useWidePage } from '@/components/SegmentDetail/useWidePage'
import { useSegmentVersionHistory } from '@/components/SegmentDetail/useSegmentVersionHistory'
import { SegmentVersionsSection } from '@/components/SegmentDetail/SegmentVersionsSection'
import TargetOverlayTabs from '@/components/target-overlays/TargetOverlayTabs'
import { CourseEditor } from '@/components/segment-editor/CourseEditor'
import SegmentEditModal from '@/components/SegmentEditModal'
import { Spinner } from '@/components/ui/Spinner'
import { ALL_VERSIONS } from '@/lib/segmentLeaderboard'
import { leaderboardEmptyReason, ownTimesEmptyReason } from '@/lib/segmentSelection'
import { useMovable } from '@/hooks/useMovable'
import { useSegmentRecalculation } from '@/hooks/useSegmentRecalculation'
import { type SegmentResultsState, useSegmentResults } from '@/hooks/useSegmentResults'

export default function SegmentDetailPage() {
  const { id } = useParams<{ id: string }>()
  const { t } = useTranslation()
  const [course, setCourse] = useState<Segment | null>(null)
  const [showEdit, setShowEdit] = useState<'all' | 'visibility' | null>(null)

  const queryClient = useQueryClient()

  const { data: me, isPending: waitingForViewer } = useQuery({
    queryKey: ['me'],
    queryFn: getMe,
    staleTime: 60_000,
  })

  // #1a fix: include_geojson=true so SegmentMinimap receives track_geojson
  const { data: segment, isLoading } = useQuery({
    queryKey: ['segment', id, 'geojson-controls-overlay-summary'],
    queryFn: () => fetchSegment(id!, { includeGeoJSON: true, includeControls: true, includeOverlaySummary: true }),
    enabled: !!id,
  })

  const history = useSegmentVersionHistory(waitingForViewer ? undefined : segment, me?.user_id, me?.is_admin)
  const results = useSegmentResults(waitingForViewer ? undefined : segment, me?.user_id)
  const { hasOwnRun } = useSegmentRecalculation(me?.user_id)
  const wide = useWidePage()
  const map = useMovable()

  if (isLoading)
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('segmentDetail.loading')}</div>
  if (!segment) return <div className="p-6 text-neutral-400">{t('segmentDetail.notFound')}</div>
  const { standing } = results
  const segmentPermissions = new Set(segment.effective_permissions ?? [])

  const header = (
    <SegmentHeader
      segment={segment}
      onShare={() => setShowEdit('visibility')}
      standing={standing.figures && <SegmentStanding {...standing.figures} />}
    />
  )

  return (
    <div className="flex flex-col gap-6">
      <SegmentTopBar
        segment={segment}
        viewer={me}
        onEditDetails={() => setShowEdit('all')}
        onEditCourse={() => setCourse(segment)}
      />

      {wide ? (
        header
      ) : (
        <div className={frameClass}>
          <div ref={map.place} />
          <div className="p-4">{header}</div>
        </div>
      )}
      {createPortal(<SegmentMinimap segment={segment} overlay={history.overlay} onHide={history.hide} />, map.host)}

      <SegmentResults
        wide={wide}
        map={<div ref={map.place} className={frameClass} />}
        segment={segment}
        viewerId={me?.user_id}
        results={results}
        ownRun={hasOwnRun(id)}
      />

      <SegmentVersionsSection segment={segment} history={history} />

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

const frameClass = 'min-w-0 overflow-hidden rounded-lg border border-neutral-200 dark:border-neutral-800'

interface ResultsProps {
  segment: Segment
  viewerId?: string
  results: SegmentResultsState
}

/** The selection and what it applies to. Below the width of a table everything stands inside the active tab. */
function SegmentResults({
  wide,
  map,
  ownRun,
  ...props
}: ResultsProps & { wide: boolean; map: ReactNode; ownRun: boolean }) {
  const { t } = useTranslation()
  const { segment, viewerId, results } = props
  const { loaded, selection, own, leaderboard } = results
  const { resolved, sources, change } = selection
  const tab = resolved?.selection.tab
  const showsChart = wide || tab === 'mine'
  // Until the own times are here, the segment tells whether a chart will stand beside the map.
  const expectsChart = sources ? !!sources.own?.length : !!viewerId && !loaded.isError && segment.ridden_count > 0
  const choice = <ResultChoice {...props} showsChart={showsChart} />

  return (
    <>
      {(wide || !tab) && choice}
      {wide && (
        <div className={`grid gap-6 ${expectsChart ? 'grid-cols-2' : ''}`}>
          {map}
          <ResultChart results={results} />
        </div>
      )}

      {resolved && tab && (
        <SegmentResultTabs
          tabs={resolved.offer.tabs}
          active={tab}
          counts={{ mine: own.isOutdated ? undefined : own.times?.length, leaderboard: leaderboard.people }}
          onSelect={next => change({ tab: next })}
        >
          {!wide && choice}
          {!wide && showsChart && <ResultChart results={results} />}
          {ownRun && (
            <p role="status" className="text-sm text-neutral-600 dark:text-neutral-300">
              {t('segmentDetail.comparison.recalculating')}
            </p>
          )}
          <ResultList {...props} />
        </SegmentResultTabs>
      )}
    </>
  )
}

/** The selection and whether what belongs to it is still loading or failed. */
function ResultChoice({ segment, results, showsChart }: ResultsProps & { showsChart: boolean }) {
  const { t } = useTranslation()
  const { loaded, selection, own, trend, standing } = results
  const { resolved, change, reset } = selection
  const parts = [loaded, own, trend, standing]
  const tab = resolved?.selection.tab
  const showsList = tab === 'mine'
  const isOutdated = (showsChart && trend.isOutdated) || (showsList && own.isOutdated)
  const ownFailed =
    loaded.timesFailed || (showsList && own.isError) || (showsChart && trend.isError) || standing.isError
  // The leaderboard and the place in the header say themselves that it is missing.
  const boardFailed = loaded.isError && tab !== 'leaderboard' && !standing.figures?.isError
  return (
    <>
      {!!resolved?.offer.sports.length && (
        <SelectionBar segment={segment} resolved={resolved} onChange={change} onReset={reset} />
      )}
      {resolved?.selection.course === ALL_VERSIONS && (
        <p className="text-sm text-neutral-600 dark:text-neutral-300">{t('segmentsList.leaderboard.caution')}</p>
      )}
      {ownFailed || boardFailed ? (
        <SegmentLoadError
          message={ownFailed ? t('segmentDetail.ownTimes.failed') : t('segmentsList.leaderboard.failed')}
          onRetry={() => {
            for (const part of parts) part.retry()
          }}
          busy={parts.some(part => part.isFetching)}
        />
      ) : (
        (!resolved || isOutdated) && (
          <p role="status" className="flex items-center gap-2 text-sm text-neutral-600 dark:text-neutral-300">
            <Spinner />
            {resolved ? t('segmentDetail.ownTimes.outdated') : t('segmentDetail.ownTimes.loading')}
          </p>
        )
      )}
    </>
  )
}

/** Times of the selection before stay until the new ones are here, but must not pass for them. */
const outdatedClass = (isOutdated: boolean) => (isOutdated ? 'opacity-50 transition-opacity' : 'transition-opacity')

function ResultChart({ results: { selection, trend } }: { results: SegmentResultsState }) {
  if (!selection.sources?.own?.length || !trend.times) return null
  return (
    <div className={`min-w-0 ${outdatedClass(trend.isOutdated)}`} aria-busy={trend.isOutdated}>
      <SegmentPerformanceChart
        performances={trend.times}
        versionChanges={trend.versionChanges}
        versionStarts={trend.versionStarts}
        isFiltered={trend.isFiltered}
      />
    </div>
  )
}

function ResultList({ segment, viewerId, results }: ResultsProps) {
  const { loaded, own, leaderboard } = results
  const { resolved, sources, change, reset } = results.selection
  if (!resolved || !sources) return null
  const { tab, sport, direction, sort } = resolved.selection
  const empty = { segment, offer: resolved.offer, onChange: change, onReset: reset }
  if (tab === 'mine') {
    return (
      <div className={outdatedClass(own.isOutdated)} aria-busy={own.isOutdated}>
        <OwnTimesList
          key={`${segment.id}/${sport}/${direction}`}
          times={own.times}
          empty={<EmptyTimes list="mine" reason={ownTimesEmptyReason(sources, resolved)} {...empty} />}
          hasRanking={!isImportedLift(segment)}
          sort={sort}
          onSort={next => change({ sort: next })}
        />
      </div>
    )
  }
  return (
    <SegmentLeaderboard
      leaderboard={leaderboard}
      viewerId={viewerId}
      loaded={loaded}
      onSort={next => change({ sort: next })}
      empty={<EmptyTimes list="leaderboard" reason={leaderboardEmptyReason(sources, resolved)} {...empty} />}
    />
  )
}
