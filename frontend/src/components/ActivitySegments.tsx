import { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchActivitySegments } from '@/api/segments'
import type { StreamPoint } from '@/api/types'
import SegmentEditorModal from '@/components/SegmentEditorModal'
import DifficultyBadge from '@/components/DifficultyBadge'
import { fmtDuration } from '@/lib/format'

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

  const trackPoints = useMemo(
    () =>
      (streams ?? []).flatMap(({ lat, lng, altitude_m, time }) =>
        lat != null && lng != null ? [{ lat, lng, elevation: altitude_m ?? null, time }] : [],
      ),
    [streams],
  )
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

      {!collapsed && efforts.length > 0 && (
        <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50">
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activitySegments.table.segment')}
                </th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activitySegments.table.time')}
                </th>
                <th className="text-center px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activitySegments.table.rank')}
                </th>
                <th className="text-center px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">PB</th>
                <th className="text-center px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activitySegments.table.direction')}
                </th>
              </tr>
            </thead>
            <tbody>
              {efforts.map((effort, i) => (
                <tr
                  key={effort.id}
                  className={`border-b border-neutral-100 dark:border-neutral-800 hover:bg-neutral-50 dark:hover:bg-neutral-800/30 transition-colors ${i % 2 !== 0 ? 'bg-neutral-50/50 dark:bg-neutral-800/20' : ''}`}
                >
                  <td className="px-3 py-2">
                    <div className="flex items-center gap-1.5">
                      <button
                        onClick={() => navigate('/segments/' + effort.segment_id)}
                        className="text-neutral-900 dark:text-neutral-100 hover:text-accent-DEFAULT cursor-pointer transition-colors text-left"
                      >
                        {effort.segment_name ?? t('activitySegments.unnamed')}
                      </button>
                      {effort.course_kind === 'checkpoint_sequence' && (
                        <span className="rounded-full bg-neutral-100 dark:bg-neutral-800 px-2 py-0.5 text-[11px] text-neutral-500 dark:text-neutral-400">
                          {t('activitySegments.checkpointCourseCompleted')}
                        </span>
                      )}
                      {effort.segment_type_meta && (
                        <DifficultyBadge
                          sac={effort.segment_type_meta?.sac_scale as string}
                          mtb={effort.segment_type_meta?.mtb_scale as string}
                          color={effort.segment_type_meta?.difficulty_color as string}
                        />
                      )}
                    </div>
                  </td>
                  <td className="px-3 py-2 text-right tabular-nums text-neutral-900 dark:text-neutral-100">
                    {fmtDuration(effort.elapsed_time_s)}
                  </td>
                  <td className="px-3 py-2 text-center">
                    {effort.rank_overall != null ? (
                      effort.rank_overall === 1 ? (
                        <span className="inline-flex items-center justify-center w-6 h-6 rounded-full bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400 font-bold text-xs">
                          1
                        </span>
                      ) : (
                        <span className="text-neutral-600 dark:text-neutral-400 text-xs">#{effort.rank_overall}</span>
                      )
                    ) : (
                      <span className="text-neutral-400 text-xs">--</span>
                    )}
                  </td>
                  <td className="px-3 py-2 text-center">
                    {effort.is_personal_best && (
                      <span className="text-xs font-bold text-amber-600 dark:text-amber-400">PB</span>
                    )}
                  </td>
                  <td className="px-3 py-2 text-center">
                    <span
                      title={
                        effort.course_kind === 'checkpoint_sequence'
                          ? t('activitySegments.checkpointCourseCompleted')
                          : effort.is_reverse
                            ? t('activitySegments.reverseDirection')
                            : t('activitySegments.referenceDirection')
                      }
                      className={`text-xs font-medium ${effort.is_reverse ? 'text-amber-500 dark:text-amber-400' : 'text-emerald-600 dark:text-emerald-400'}`}
                    >
                      {effort.course_kind === 'checkpoint_sequence'
                        ? t('activitySegments.completed')
                        : effort.is_reverse
                          ? t('activitySegments.reverseShort')
                          : t('activitySegments.normalShort')}
                    </span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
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
