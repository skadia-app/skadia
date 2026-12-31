import { type ReactNode, useEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchActivitySegmentComparison, fetchActivitySegments } from '@/api/segments'
import type { SegmentEffort, SegmentEffortComparison } from '@/api/segments'
import type { StreamPoint } from '@/api/types'
import { recordedPoints } from './segment-editor/rideCourse'
import SegmentEditorModal from '@/components/SegmentEditorModal'
import DifficultyBadge from '@/components/DifficultyBadge'
import { fmtDuration } from '@/lib/format'
import { activityEffortDirectionLabel } from '@/lib/segmentDirection'
import {
  countsInRanking,
  fmtTimeGap,
  type OverallStanding,
  type OwnStanding,
  overallStanding,
  ownStanding,
} from '@/lib/segmentEffortPlaces'
import { effortCourseLabel } from '@/lib/segmentLeaderboard'

const activitySegmentsRefreshDelaysMs = [1_000, 2_500, 5_000, 10_000]

interface Props {
  activityId: string
  /** GPS stream data — enables the buttons to create a segment or a lap course when present. */
  streams?: StreamPoint[]
  /** Sport type of the activity — pre-fills the sport group in the creation panel. */
  activitySportType?: string
}

export default function ActivitySegments({ activityId, streams }: Props) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [collapsed, setCollapsed] = useState(false)
  const [editorMode, setEditorMode] = useState<'track' | 'lap' | null>(null)
  const refreshTimersRef = useRef<ReturnType<typeof setTimeout>[]>([])

  const { data: efforts = [], isLoading } = useQuery({
    queryKey: ['activity-segments', activityId],
    queryFn: () => fetchActivitySegments(activityId),
  })

  // The comparison with everyone is slower than the own times and never holds
  // them up. Its key continues that of the efforts, so both always reload
  // together. An older server sends no row that counts and is not asked.
  const comparable = efforts.some(effort => countsInRanking(effort) && !effort.segment_hidden)
  const comparison = useQuery({
    queryKey: ['activity-segments', activityId, 'comparison'],
    queryFn: () => fetchActivitySegmentComparison(activityId),
    enabled: comparable,
  })
  const comparisonByEffort = useMemo(
    () => new Map((comparison.data ?? []).map(entry => [entry.effort_id, entry])),
    [comparison.data],
  )
  const comparisonLoading = comparable && comparison.isFetching && !comparison.data
  const comparisonFailed = comparable && comparison.isError && !comparison.isFetching

  const trackPoints = useMemo(() => recordedPoints(streams ?? []), [streams])
  const hasGps = trackPoints.length >= 2

  const clearScheduledRefreshes = () => {
    for (const timer of refreshTimersRef.current) {
      clearTimeout(timer)
    }
    refreshTimersRef.current = []
  }

  const scheduleActivitySegmentRefreshes = () => {
    clearScheduledRefreshes()
    refreshTimersRef.current = activitySegmentsRefreshDelaysMs.map(delay =>
      setTimeout(() => {
        queryClient.refetchQueries({
          queryKey: ['activity-segments', activityId],
          type: 'active',
        })
      }, delay),
    )
  }

  useEffect(() => clearScheduledRefreshes, [activityId])

  if (isLoading) return null

  return (
    <div>
      <div className="flex flex-wrap items-center justify-between gap-2 mb-3">
        <button onClick={() => setCollapsed(!collapsed)} className="flex items-center gap-2 cursor-pointer group">
          <svg
            className={`w-4 h-4 text-neutral-400 transition-transform ${collapsed ? '' : 'rotate-90'}`}
            fill="none"
            viewBox="0 0 24 24"
            stroke="currentColor"
            strokeWidth={2}
          >
            <path strokeLinecap="round" strokeLinejoin="round" d="M9 5l7 7-7 7" />
          </svg>
          <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 group-hover:text-accent-DEFAULT transition-colors">
            {t('activitySegments.title')}
          </h2>
          {efforts.length > 0 && <span className="text-sm text-neutral-400">({efforts.length})</span>}
        </button>

        {hasGps && (
          <div className="flex flex-wrap gap-2">
            <CreateButton
              label={t('activitySegments.createSegment')}
              title={t('activitySegments.createSegmentTitle')}
              onClick={() => setEditorMode('track')}
            />
            <CreateButton
              label={t('activitySegments.createLap')}
              title={t('activitySegments.createLapTitle')}
              onClick={() => setEditorMode('lap')}
            />
          </div>
        )}
      </div>

      {/* Full-screen editor modal */}
      {editorMode && hasGps && (
        <SegmentEditorModal
          mode={editorMode}
          trackPoints={trackPoints}
          sourceActivityId={activityId}
          onSuccess={() => {
            setEditorMode(null)
            queryClient.invalidateQueries({ queryKey: ['segments'] })
            scheduleActivitySegmentRefreshes()
          }}
          onClose={() => setEditorMode(null)}
        />
      )}

      {!collapsed && efforts.length === 0 && !editorMode && (
        <p className="text-sm text-neutral-400 dark:text-neutral-500">{t('activitySegments.empty')}</p>
      )}

      {!collapsed && efforts.length > 0 && comparisonFailed && (
        <div
          role="alert"
          className="mb-3 flex flex-wrap items-center justify-between gap-x-3 gap-y-1 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800 dark:border-red-800 dark:bg-red-950/30 dark:text-red-200"
        >
          <span>{t('activitySegments.comparisonFailed')}</span>
          <button
            type="button"
            onClick={() => comparison.refetch()}
            className="cursor-pointer font-medium underline-offset-2 hover:underline"
          >
            {t('common.retry')}
          </button>
        </div>
      )}

      {!collapsed && efforts.length > 0 && (
        <div className="overflow-hidden rounded-lg border border-neutral-200 dark:border-neutral-800">
          {/* One status for the whole table; the placeholders in the rows are silent. */}
          <span role="status" className="sr-only">
            {comparisonLoading && t('activitySegments.comparisonLoading')}
          </span>
          {/* Below the sm width every row is a block: name and time, then one labelled line per column. */}
          <table className="block w-full text-sm sm:table">
            <thead className="hidden sm:table-header-group">
              <tr className="border-b border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50">
                <th className={`text-left ${headerClass}`}>{t('activitySegments.table.segment')}</th>
                <th className={`text-right ${headerClass}`}>{t('activitySegments.table.time')}</th>
                <th className={`text-left ${headerClass}`}>{t('activitySegments.table.ownBest')}</th>
                <th className={`text-left ${headerClass}`}>{t('activitySegments.table.overallBest')}</th>
                <th className={`text-left ${headerClass}`}>{t('activitySegments.table.direction')}</th>
              </tr>
            </thead>
            <tbody className="block sm:table-row-group">
              {efforts.map((effort, i) => (
                <EffortRow
                  key={effort.id}
                  effort={effort}
                  comparison={comparisonByEffort.get(effort.id)}
                  comparisonLoading={comparisonLoading}
                  striped={i % 2 !== 0}
                  onOpenSegment={() => navigate('/segments/' + effort.segment_id)}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

const headerClass = 'px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400'
const ownRankKeys = {
  1: 'activitySegments.ownRank.best',
  2: 'activitySegments.ownRank.second',
  3: 'activitySegments.ownRank.third',
} as const
const dash = <span className="text-xs text-neutral-400">–</span>

function EffortRow({
  effort,
  comparison,
  comparisonLoading,
  striped,
  onOpenSegment,
}: {
  effort: SegmentEffort
  comparison: SegmentEffortComparison | undefined
  comparisonLoading: boolean
  striped: boolean
  onOpenSegment: () => void
}) {
  const { t } = useTranslation()
  const counts = countsInRanking(effort)
  const overall = overallStanding(effort, comparison)
  const awaitingComparison = comparisonLoading && counts && !effort.segment_hidden
  const directionLabel = activityEffortDirectionLabel(effort, t)

  return (
    <tr
      className={`grid grid-cols-[minmax(0,1fr)_auto] gap-x-3 gap-y-1 px-3 py-2 sm:table-row sm:p-0 border-b border-neutral-100 dark:border-neutral-800 last:border-b-0 hover:bg-neutral-50 dark:hover:bg-neutral-800/30 transition-colors ${striped ? 'bg-neutral-50/50 dark:bg-neutral-800/20' : ''}`}
    >
      <SegmentCell effort={effort} onOpenSegment={onOpenSegment} />
      <td className="block text-right tabular-nums text-neutral-900 dark:text-neutral-100 sm:table-cell sm:px-3 sm:py-2">
        {fmtDuration(effort.elapsed_time_s)}
      </td>
      <DetailCell label={t('activitySegments.table.ownBest')}>
        <OwnStandingMark standing={ownStanding(effort)} />
      </DetailCell>
      <DetailCell label={t('activitySegments.table.overallBest')} empty={!counts || (!overall && !awaitingComparison)}>
        {counts ? <OverallStandingMark standing={overall} loading={awaitingComparison} /> : dash}
      </DetailCell>
      <DetailCell label={t('activitySegments.table.direction')} empty={!directionLabel}>
        {directionLabel ? (
          <span
            className={`text-xs font-medium ${effort.is_reverse ? 'text-amber-500 dark:text-amber-400' : 'text-emerald-600 dark:text-emerald-400'}`}
          >
            {directionLabel}
          </span>
        ) : (
          dash
        )}
      </DetailCell>
    </tr>
  )
}

/** Name of the segment and what is known of its course. A hidden segment keeps its name alone. */
function SegmentCell({ effort, onOpenSegment }: { effort: SegmentEffort; onOpenSegment: () => void }) {
  const { t } = useTranslation()
  const name = effort.segment_name ?? t('activitySegments.unnamed')
  const courseLabel = effortCourseLabel(effort.course, t)
  return (
    <td className="block min-w-0 sm:table-cell sm:px-3 sm:py-2">
      {effort.segment_hidden ? (
        <span className="wrap-anywhere text-neutral-900 dark:text-neutral-100">{name}</span>
      ) : (
        <div className="flex flex-wrap items-center gap-1.5">
          <button
            onClick={onOpenSegment}
            className="wrap-anywhere text-neutral-900 dark:text-neutral-100 hover:text-accent-DEFAULT cursor-pointer transition-colors text-left"
          >
            {name}
          </button>
          {effort.course_kind === 'checkpoint_sequence' && (
            <span className="rounded-full bg-neutral-100 dark:bg-neutral-800 px-2 py-0.5 text-[11px] text-neutral-500 dark:text-neutral-400">
              {t('activitySegments.checkpointCourseCompleted')}
            </span>
          )}
          {effort.segment_type_meta && (
            <DifficultyBadge
              sac={effort.segment_type_meta.sac_scale as string}
              mtb={effort.segment_type_meta.mtb_scale as string}
              color={effort.segment_type_meta.difficulty_color as string}
            />
          )}
        </div>
      )}
      {courseLabel && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{courseLabel}</div>}
    </td>
  )
}

function OwnStandingMark({ standing }: { standing: OwnStanding | null }) {
  const { t } = useTranslation()
  if (!standing) return dash
  return (
    <>
      {standing.rank && (
        <span
          className={`text-xs font-semibold ${standing.rank === 1 ? 'text-amber-600 dark:text-amber-400' : 'text-neutral-700 dark:text-neutral-300'}`}
        >
          {t(ownRankKeys[standing.rank])}
        </span>
      )}
      {standing.gapS != null && <TimeGap seconds={standing.gapS} />}
    </>
  )
}

/** Empty without a comparison, unless it is still loading. */
function OverallStandingMark({ standing, loading }: { standing: OverallStanding | null; loading: boolean }) {
  const { t } = useTranslation()
  if (!standing) {
    if (!loading) return null
    return (
      <span
        aria-hidden="true"
        data-testid="comparison-placeholder"
        className="inline-block h-3 w-14 animate-pulse rounded bg-neutral-200 dark:bg-neutral-700"
      />
    )
  }
  return (
    <>
      {standing.record ? (
        <span className="text-xs font-semibold text-amber-600 dark:text-amber-400">{t('activitySegments.record')}</span>
      ) : (
        <TimeGap seconds={standing.gapS} />
      )}
      {standing.place != null && (
        <span className="text-xs text-neutral-600 dark:text-neutral-400">
          {t('segmentsList.leaderboard.placeOfPeople', { place: standing.place, count: standing.participants })}
        </span>
      )}
    </>
  )
}

/** A column of the table. Below the sm width it is a line with its own label, left out if it says nothing. */
function DetailCell({ label, empty, children }: { label: string; empty?: boolean; children: ReactNode }) {
  return (
    <td
      className={`col-span-2 items-baseline justify-between gap-3 sm:table-cell sm:px-3 sm:py-2 ${empty ? 'hidden' : 'flex'}`}
    >
      <span className="text-xs text-neutral-500 dark:text-neutral-400 sm:hidden">{label}</span>
      <span className="inline-flex flex-wrap items-baseline justify-end gap-x-2 sm:justify-start">{children}</span>
    </td>
  )
}

function TimeGap({ seconds }: { seconds: number }) {
  return <span className="text-xs tabular-nums text-neutral-700 dark:text-neutral-300">{fmtTimeGap(seconds)}</span>
}

function CreateButton({ label, title, onClick }: { label: string; title: string; onClick: () => void }) {
  return (
    <button
      onClick={onClick}
      className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg
                 border border-neutral-200 dark:border-neutral-700
                 text-neutral-700 dark:text-neutral-300
                 hover:bg-orange-50 dark:hover:bg-orange-900/20 hover:border-orange-300 dark:hover:border-orange-700
                 hover:text-accent-600 dark:hover:text-orange-400
                 cursor-pointer transition-colors"
      title={title}
    >
      <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
        <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
      </svg>
      {label}
    </button>
  )
}
