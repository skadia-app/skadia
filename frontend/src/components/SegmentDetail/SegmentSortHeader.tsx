import { ArrowDown, ArrowUp, ArrowUpDown } from 'lucide-react'
import { type SegmentSort, toggleSort } from '@/lib/segmentSort'
import { cn } from '@/lib/utils'

interface SegmentSortHeaderProps {
  by: SegmentSort['by']
  label: string
  sort: SegmentSort
  onSort: (sort: SegmentSort) => void
  className?: string
}

/** A column header that sorts a list of times. */
export function SegmentSortHeader({ by, label, sort, onSort, className }: SegmentSortHeaderProps) {
  const active = sort.by === by
  const Icon = !active ? ArrowUpDown : sort.order === 'asc' ? ArrowUp : ArrowDown
  return (
    <th
      scope="col"
      aria-sort={active ? (sort.order === 'asc' ? 'ascending' : 'descending') : 'none'}
      className={className}
    >
      <button
        type="button"
        onClick={() => onSort(toggleSort(sort, by))}
        className={cn(
          'inline-flex cursor-pointer items-center gap-1 rounded hover:text-neutral-900 dark:hover:text-neutral-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
          active && 'font-semibold text-neutral-900 dark:text-neutral-100',
        )}
      >
        {label}
        <Icon className="h-3 w-3 shrink-0" aria-hidden />
      </button>
    </th>
  )
}
