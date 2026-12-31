import { cn } from '@/lib/utils'

const MEDALS = [
  'bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400',
  'bg-neutral-200 dark:bg-neutral-700 text-neutral-700 dark:text-neutral-200',
  'bg-orange-200/70 dark:bg-orange-900/40 text-orange-900 dark:text-orange-300',
]

/** A place in a list: the first three stand out by a filled circle, a time without one has a dash. */
export function RankBadge({ rank }: { rank?: number }) {
  if (rank == null) return <span className="inline-block w-6 text-center">–</span>
  return (
    <span
      className={cn(
        'inline-flex h-6 min-w-6 items-center justify-center tabular-nums',
        MEDALS[rank - 1] && `rounded-full text-xs font-bold ${MEDALS[rank - 1]}`,
      )}
    >
      {rank}
    </span>
  )
}
