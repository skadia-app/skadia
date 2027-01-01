import { useTranslation } from 'react-i18next'
import type { LeaderboardEntry } from '@/api/segments'
import { fmtDateCompact, fmtDuration } from '@/lib/format'
import { fmtTimeGap } from '@/lib/segmentEffortPlaces'
import type { SegmentSort } from '@/lib/segmentSort'
import { cn } from '@/lib/utils'
import { RankBadge } from './RankBadge'
import { SegmentSortHeader } from './SegmentSortHeader'

interface LeaderboardTableProps {
  entries: LeaderboardEntry[]
  /** Marks the entry of the viewer among those of others. */
  viewerId?: string
  /** How many entries are shown in their order. The one after them is set apart. */
  listed: number
  sort: SegmentSort
  /** Missing if the server does not sort. */
  onSort?: (sort: SegmentSort) => void
  /** A table, or two lines for each person on a narrow screen. */
  wide: boolean
}

const secondary = 'text-neutral-600 dark:text-neutral-400'

export function LeaderboardTable({ entries, viewerId, listed, sort, onSort, wide }: LeaderboardTableProps) {
  const rows = entries.map((entry, index) => {
    const own = !!viewerId && entry.user_id === viewerId
    // Place 1 is the reference itself. An older server does not name its time.
    const hasGap = entry.best_time_s !== undefined && entry.rank_overall !== 1
    return {
      entry,
      own,
      gap: hasGap ? fmtTimeGap(entry.elapsed_time_s - entry.best_time_s!) : '',
      day: entry.local_date ? fmtDateCompact(entry.local_date, 'UTC') : fmtDateCompact(entry.started_at),
      className: cn(
        'border-b border-neutral-100 dark:border-neutral-800',
        own && 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15',
        index >= listed && 'border-t-4 border-double border-t-neutral-300 dark:border-t-neutral-600',
      ),
    }
  })
  return wide ? <PeopleTable rows={rows} sort={sort} onSort={onSort} /> : <PeopleCards rows={rows} />
}

interface Row {
  entry: LeaderboardEntry
  own: boolean
  gap: string
  day: string
  className: string
}

const ownBar = 'shadow-[inset_3px_0_0_var(--color-accent-DEFAULT)]'

function PeopleTable({ rows, sort, onSort }: { rows: Row[] } & Pick<LeaderboardTableProps, 'sort' | 'onSort'>) {
  const { t } = useTranslation()
  const sortHeader = (by: SegmentSort['by'], className: string) => {
    const label = t(`segmentsList.leaderboard.columns.${by}`)
    if (onSort) return <SegmentSortHeader by={by} label={label} sort={sort} onSort={onSort} className={className} />
    return (
      <th scope="col" className={className}>
        {label}
      </th>
    )
  }
  const number = 'whitespace-nowrap px-3 text-right tabular-nums'
  return (
    <table className="w-full">
      <thead>
        <tr className="whitespace-nowrap border-b border-neutral-200 dark:border-neutral-700 text-left text-neutral-500 dark:text-neutral-400 [&>th]:py-2 [&>th]:font-medium">
          <th scope="col" className="px-3">
            {t('segmentsList.leaderboard.columns.rank')}
          </th>
          <th scope="col" className="px-3">
            {t('segmentsList.leaderboard.columns.name')}
          </th>
          {sortHeader('time', 'px-3 text-right')}
          {onSort && (
            <th scope="col" className="px-3 text-right">
              {t('segmentsList.leaderboard.columns.gap')}
            </th>
          )}
          {sortHeader('date', 'px-3')}
          <th scope="col" className="px-3">
            {t('segmentsList.leaderboard.columns.gear')}
          </th>
        </tr>
      </thead>
      <tbody>
        {rows.map(({ entry, own, gap, day, className }) => (
          <tr key={entry.id} aria-current={own || undefined} className={cn(className, '[&>td]:py-2')}>
            <td className={cn('px-3', own && ownBar)}>
              <RankBadge rank={entry.rank_overall} />
            </td>
            <td className={cn('w-1/2 px-3', own && 'font-semibold')}>{entry.display_name}</td>
            <td className={`${number} font-semibold`}>{fmtDuration(entry.elapsed_time_s)}</td>
            {onSort && <td className={`${number} ${secondary}`}>{gap}</td>}
            <td className={`whitespace-nowrap px-3 tabular-nums ${secondary}`}>{day}</td>
            <td className={`w-1/2 px-3 ${secondary}`}>{entry.gear_name || '–'}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function PeopleCards({ rows }: { rows: Row[] }) {
  return (
    <ul>
      {rows.map(({ entry, own, gap, day, className }) => (
        <li
          key={entry.id}
          aria-current={own || undefined}
          className={cn(className, 'flex items-center gap-3 px-1 py-2.5', own && ownBar)}
        >
          <span className="w-8 shrink-0 text-center">
            <RankBadge rank={entry.rank_overall} />
          </span>
          <span className="min-w-0 flex-1">
            <span className="block font-medium">{entry.display_name}</span>
            <span className={`block text-xs ${secondary}`}>{entry.gear_name ? `${day}, ${entry.gear_name}` : day}</span>
          </span>
          <span className="shrink-0 self-start text-right tabular-nums">
            <span className="block font-semibold">{fmtDuration(entry.elapsed_time_s)}</span>
            <span className={`block text-xs ${secondary}`}>{gap}</span>
          </span>
        </li>
      ))}
    </ul>
  )
}
