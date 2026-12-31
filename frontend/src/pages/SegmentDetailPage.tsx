import { useState, type ReactNode } from 'react'
import { useParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getMe } from '@/api/auth'
import { fetchSegment, isImportedLift, type Segment } from '@/api/segments'
import { useSegmentRecalculation } from '@/hooks/useSegmentRecalculation'
import { SegmentStanding } from '@/components/SegmentDetail/SegmentStanding'
import { SegmentMinimap } from '@/components/SegmentDetail/SegmentMinimap'
import { EmptyTimes } from '@/components/SegmentDetail/EmptyTimes'
import { OwnTimesList } from '@/components/SegmentDetail/OwnTimesList'
import { SegmentLeaderboard } from '@/components/SegmentDetail/SegmentLeaderboard'
import { SegmentLoadError } from '@/components/SegmentDetail/SegmentLoadError'
import { SegmentPerformanceChart } from '@/components/SegmentDetail/SegmentPerformanceChart'
import { SegmentResultTabs } from '@/components/SegmentDetail/SegmentResultTabs'
import { SelectionBar } from '@/components/SegmentDetail/SelectionBar'
import { SegmentHeader } from '@/components/SegmentDetail/SegmentHeader'
import { useSegmentVersionHistory } from '@/components/SegmentDetail/useSegmentVersionHistory'
import { SegmentVersionsSection } from '@/components/SegmentDetail/SegmentVersionsSection'
import TargetOverlayTabs from '@/components/target-overlays/TargetOverlayTabs'
import { CourseEditor } from '@/components/segment-editor/CourseEditor'
import SegmentEditModal from '@/components/SegmentEditModal'
import { Spinner } from '@/components/ui/Spinner'
import { ALL_VERSIONS } from '@/lib/segmentLeaderboard'
import { leaderboardEmptyReason, ownTimesEmptyReason } from '@/lib/segmentSelection'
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

  const { hasOwnRun } = useSegmentRecalculation(me?.user_id)
  const ownRun = hasOwnRun(id)

  // #1a fix: include_geojson=true so SegmentMinimap receives track_geojson
  const { data: segment, isLoading } = useQuery({
    queryKey: ['segment', id, 'geojson-controls-overlay-summary'],
    queryFn: () => fetchSegment(id!, { includeGeoJSON: true, includeControls: true, includeOverlaySummary: true }),
    enabled: !!id,
  })

  const history = useSegmentVersionHistory(waitingForViewer ? undefined : segment, me?.user_id, me?.is_admin)
  const results = useSegmentResults(waitingForViewer ? undefined : segment, me?.user_id)

  if (isLoading)
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('segmentDetail.loading')}</div>
  if (!segment) return <div className="p-6 text-neutral-400">{t('segmentDetail.notFound')}</div>
  const { standing } = results
  const segmentPermissions = new Set(segment.effective_permissions ?? [])

  return (
    <div className="flex flex-col gap-6">
      <SegmentHeader
        segment={segment}
        viewer={me}
        onEdit={setShowEdit}
        onEditCourse={() => setCourse(segment)}
        standing={standing.figures && <SegmentStanding {...standing.figures} />}
      />

      <SegmentResults
        minimap={<SegmentMinimap segment={segment} overlay={history.overlay} onHide={history.hide} />}
        segment={segment}
        viewerId={me?.user_id}
        results={results}
        ownRun={ownRun}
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

function SegmentResults({
  minimap,
  segment,
  viewerId,
  results,
  ownRun,
}: {
  minimap: ReactNode
  segment: Segment
  viewerId?: string
  results: SegmentResultsState
  ownRun: boolean
}) {
  const { t } = useTranslation()
  const { loaded, selection, own, trend, leaderboard, standing } = results
  const { resolved, sources, change, reset } = selection
  const tab = resolved?.selection.tab
  const isOutdated = trend.isOutdated || (tab === 'mine' && own.isOutdated)
  const isError = loaded.isError || own.isError || trend.isError || standing.isError
  // Times of the selection before stay until the new ones are here, but must not pass for them.
  const outdated = (state: { isOutdated: boolean }) =>
    state.isOutdated ? 'opacity-50 transition-opacity' : 'transition-opacity'
  return (
    <>
      {ownRun && (
        <p role="status" className="text-sm text-neutral-600 dark:text-neutral-300">
          {t('segmentDetail.comparison.recalculating')}
        </p>
      )}

      {!!resolved?.offer.sports.length && (
        <SelectionBar segment={segment} resolved={resolved} onChange={change} onReset={reset} />
      )}
      {resolved?.selection.course === ALL_VERSIONS && (
        <p className="text-sm text-neutral-600 dark:text-neutral-300">{t('segmentsList.leaderboard.caution')}</p>
      )}

      {isError ? (
        <SegmentLoadError
          message={viewerId ? t('segmentDetail.ownTimes.failed') : t('segmentsList.leaderboard.failed')}
          onRetry={() => {
            for (const part of [loaded, own, trend, standing]) part.retry()
          }}
          busy={loaded.isFetching || own.isFetching || trend.isFetching || standing.isFetching}
        />
      ) : (
        (!resolved || isOutdated) && (
          <p role="status" className="flex items-center gap-2 text-sm text-neutral-600 dark:text-neutral-300">
            <Spinner />
            {resolved ? t('segmentDetail.ownTimes.outdated') : t('segmentDetail.ownTimes.loading')}
          </p>
        )
      )}

      {/* Minimap + Performance Chart */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        {minimap}
        {!!sources?.own?.length && trend.times && (
          <div className={`min-w-0 ${outdated(trend)}`} aria-busy={trend.isOutdated}>
            <SegmentPerformanceChart
              performances={trend.times}
              versionChanges={trend.versionChanges}
              versionStarts={trend.versionStarts}
              isFiltered={trend.isFiltered}
            />
          </div>
        )}
      </div>

      {resolved && sources && tab && (
        <SegmentResultTabs
          tabs={resolved.offer.tabs}
          active={tab}
          counts={{ mine: own.isOutdated ? undefined : own.times?.length, leaderboard: leaderboard.people }}
          onSelect={next => change({ tab: next })}
        >
          {tab === 'mine' ? (
            <div className={outdated(own)} aria-busy={own.isOutdated}>
              <OwnTimesList
                key={`${segment.id}/${resolved.selection.sport}/${resolved.selection.direction}`}
                times={own.times}
                empty={
                  <EmptyTimes
                    list="mine"
                    reason={ownTimesEmptyReason(sources, resolved)}
                    segment={segment}
                    offer={resolved.offer}
                    onChange={change}
                    onReset={reset}
                  />
                }
                hasRanking={!isImportedLift(segment)}
                sort={resolved.selection.sort}
                onSort={sort => change({ sort })}
              />
            </div>
          ) : (
            <SegmentLeaderboard
              leaderboard={leaderboard}
              viewerId={viewerId}
              loaded={loaded}
              onSort={sort => change({ sort })}
              empty={
                <EmptyTimes
                  list="leaderboard"
                  reason={leaderboardEmptyReason(sources, resolved)}
                  segment={segment}
                  offer={resolved.offer}
                  onChange={change}
                  onReset={reset}
                />
              }
            />
          )}
        </SegmentResultTabs>
      )}
    </>
  )
}
