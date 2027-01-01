import { useTranslation } from 'react-i18next'
import type { LeaderboardEntry } from '@/api/segments'
import { fmtDateCompact, fmtDuration } from '@/lib/format'
import { cn } from '@/lib/utils'
import { RankBadge } from './RankBadge'

/** The server lists this many people, and the viewer after them if further back. */
const LISTED_PEOPLE = 100

/** viewerId marks the entry of the viewer among those of others. */
export function LeaderboardTable({ entries, viewerId }: { entries: LeaderboardEntry[]; viewerId?: string }) {
  const { t } = useTranslation()
  const isOwn = (entry: LeaderboardEntry) => !!viewerId && entry.user_id === viewerId
  return (
    <table className="w-full text-xs sm:text-sm">
      <thead>
        <tr className="border-b border-neutral-200 dark:border-neutral-700 text-left whitespace-nowrap text-neutral-600 dark:text-neutral-400">
          <th className="py-2 pr-3">{t('segmentsList.leaderboard.columns.rank')}</th>
          <th>{t('segmentsList.leaderboard.columns.athlete')}</th>
          <th className="pl-2 text-right">{t('segmentsList.leaderboard.columns.time')}</th>
          <th className="pl-3 sm:pl-6">{t('segmentsList.leaderboard.columns.date')}</th>
          <th className="hidden sm:table-cell pl-6">{t('segmentsList.leaderboard.columns.gear')}</th>
        </tr>
      </thead>
      <tbody>
        {entries.map((entry, index) => (
          <tr
            key={entry.id}
            aria-current={isOwn(entry) || undefined}
            className={cn(
              'border-b border-neutral-100 dark:border-neutral-800',
              isOwn(entry)
                ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 font-medium'
                : 'even:bg-neutral-50/50 dark:even:bg-neutral-800/20',
              // The viewer's entry follows the end of the list.
              isOwn(entry) &&
                index >= LISTED_PEOPLE &&
                'border-t-4 border-double border-t-neutral-300 dark:border-t-neutral-600',
            )}
          >
            <td className="py-2 pr-3 whitespace-nowrap">
              <RankBadge rank={entry.rank_overall} />
            </td>
            <td className="w-full sm:w-1/2 py-2">
              {entry.display_name}
              {entry.gear_name && (
                <span className="block sm:hidden text-neutral-600 dark:text-neutral-400">{entry.gear_name}</span>
              )}
            </td>
            <td className="pl-2 text-right tabular-nums whitespace-nowrap">{fmtDuration(entry.elapsed_time_s)}</td>
            <td className="pl-3 sm:pl-6 whitespace-nowrap">
              {entry.local_date ? fmtDateCompact(entry.local_date, 'UTC') : fmtDateCompact(entry.started_at)}
            </td>
            <td className="hidden sm:table-cell sm:w-1/2 pl-6 text-neutral-600 dark:text-neutral-400">
              {entry.gear_name ?? '–'}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}
