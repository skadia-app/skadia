import { useState, useMemo, useEffect } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchSegmentLeaderboard, type Segment, type SegmentLeaderboardQuery } from '@/api/segments'
import { fmtDuration, fmtDateNumeric } from '@/lib/format'
import { ModalShell } from '@/components/ui/ModalShell'

export function LeaderboardModal({
  segmentId,
  segmentName,
  segment,
  onClose,
  dateLocale,
}: {
  segmentId: string
  segmentName: string
  segment?: Segment
  onClose: () => void
  dateLocale: string
}) {
  const { t } = useTranslation()
  const [direction, setDirection] = useState<'all' | 'forward' | 'reverse'>('all')
  const [audience, setAudience] = useState<'all' | 'mine'>('all')
  const [leaderboardScope, setLeaderboardScope] =
    useState<NonNullable<SegmentLeaderboardQuery['scope']>>('current_version')

  const isCheckpointCourse = segment?.course_kind === 'checkpoint_sequence'
  useEffect(() => {
    if (isCheckpointCourse && direction === 'reverse') setDirection('all')
  }, [direction, isCheckpointCourse])

  const effectiveDirection = isCheckpointCourse && direction === 'reverse' ? 'all' : direction
  const isReverse = effectiveDirection === 'all' ? undefined : effectiveDirection === 'forward' ? false : true
  const leaderboardQuery = useMemo<SegmentLeaderboardQuery>(
    () => ({
      is_reverse: isReverse,
      only_mine: audience === 'mine',
      scope: leaderboardScope,
      ...(leaderboardScope === 'current_version' || leaderboardScope === 'version'
        ? { version_id: segment?.segment_version_id }
        : {}),
      ...(leaderboardScope === 'equivalence_group'
        ? { leaderboard_equivalence_group_id: segment?.leaderboard_equivalence_group_id }
        : {}),
    }),
    [audience, isReverse, leaderboardScope, segment?.leaderboard_equivalence_group_id, segment?.segment_version_id],
  )

  const { data: entries = [], isLoading } = useQuery({
    queryKey: ['segment-leaderboard', segmentId, leaderboardQuery],
    queryFn: () => fetchSegmentLeaderboard(segmentId, leaderboardQuery),
  })

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-2xl"
      ariaLabel={t('segmentsList.leaderboard.title')}
      className="w-full mx-4 max-h-[80vh] flex flex-col p-0"
    >
      <div className="flex items-center justify-between p-4 border-b border-neutral-200 dark:border-neutral-800">
        <div>
          <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
            {t('segmentsList.leaderboard.title')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{segmentName}</p>
        </div>
        <div className="flex items-center gap-3">
          {/* Scope: all / mine */}
          <div className="flex gap-1">
            {(['all', 'mine'] as const).map(s => (
              <button
                key={s}
                onClick={() => setAudience(s)}
                className={`px-2 py-1 text-xs rounded cursor-pointer ${audience === s ? 'bg-neutral-700 text-white dark:bg-neutral-200 dark:text-neutral-900' : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'}`}
              >
                {s === 'all' ? t('common.all') : t('segmentsList.leaderboard.onlyMine')}
              </button>
            ))}
          </div>
          <select
            aria-label={t('segmentsList.leaderboard.scopeAria')}
            value={leaderboardScope}
            onChange={event => setLeaderboardScope(event.target.value as NonNullable<SegmentLeaderboardQuery['scope']>)}
            className="rounded bg-neutral-100 px-2 py-1 text-xs text-neutral-700 dark:bg-neutral-800 dark:text-neutral-200"
          >
            <option value="current_version">{t('segmentsList.leaderboard.scopes.currentVersion')}</option>
            <option value="equivalence_group" disabled={!segment?.leaderboard_equivalence_group_id}>
              {t('segmentsList.leaderboard.scopes.equivalenceGroup')}
            </option>
            <option value="sport_overall">{t('segmentsList.leaderboard.scopes.overall')}</option>
          </select>
          {/* Direction */}
          <div className="flex gap-1">
            {(isCheckpointCourse ? (['all', 'forward'] as const) : (['all', 'forward', 'reverse'] as const)).map(
              dir => (
                <button
                  key={dir}
                  onClick={() => setDirection(dir)}
                  className={`px-2 py-1 text-xs rounded cursor-pointer ${effectiveDirection === dir ? 'bg-accent-DEFAULT text-white' : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'}`}
                >
                  {dir === 'all' ? t('common.all') : dir === 'forward' ? '→' : '←'}
                </button>
              ),
            )}
          </div>
          <button
            aria-label={t('common.close')}
            onClick={onClose}
            className="cursor-pointer p-2 rounded-lg text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
          >
            <svg className="w-5 h-5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M6 18L18 6M6 6l12 12" />
            </svg>
          </button>
        </div>
      </div>

      <div className="overflow-y-auto flex-1 p-4">
        {isLoading ? (
          <div className="flex items-center justify-center h-32 text-neutral-400">
            {t('segmentsList.leaderboard.loading')}
          </div>
        ) : entries.length === 0 ? (
          <div className="flex items-center justify-center h-32 text-neutral-400">
            {t('segmentsList.leaderboard.empty')}
          </div>
        ) : (
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-neutral-200 dark:border-neutral-700">
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('segmentsList.leaderboard.columns.rank')}
                </th>
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('segmentsList.leaderboard.columns.athlete')}
                </th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('segmentsList.leaderboard.columns.time')}
                </th>
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('segmentsList.leaderboard.columns.date')}
                </th>
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('segmentsList.leaderboard.columns.gear')}
                </th>
              </tr>
            </thead>
            <tbody>
              {entries.map((entry, i) => (
                <tr
                  key={`${entry.activity_id}-${i}`}
                  className={`border-b border-neutral-100 dark:border-neutral-800 ${i % 2 !== 0 ? 'bg-neutral-50/50 dark:bg-neutral-800/20' : ''}`}
                >
                  <td className="px-3 py-2 text-neutral-900 dark:text-neutral-100">
                    {entry.rank_overall != null ? (
                      entry.rank_overall === 1 ? (
                        <span className="inline-flex items-center justify-center w-6 h-6 rounded-full bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400 font-bold text-xs">
                          1
                        </span>
                      ) : (
                        <span className="text-neutral-600 dark:text-neutral-400">#{entry.rank_overall}</span>
                      )
                    ) : (
                      <span className="text-neutral-600 dark:text-neutral-400">–</span>
                    )}
                  </td>
                  <td className="px-3 py-2 text-neutral-900 dark:text-neutral-100">{entry.display_name}</td>
                  <td className="px-3 py-2 text-right tabular-nums text-neutral-900 dark:text-neutral-100">
                    {fmtDuration(entry.elapsed_time_s)}
                  </td>
                  <td className="px-3 py-2 text-neutral-500 dark:text-neutral-400">
                    {fmtDateNumeric(entry.started_at, undefined, dateLocale)}
                  </td>
                  <td className="px-3 py-2 text-neutral-500 dark:text-neutral-400">{entry.gear_name ?? '--'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </ModalShell>
  )
}
