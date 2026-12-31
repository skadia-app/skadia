import { useTranslation } from 'react-i18next'
import type { SegmentSort } from '@/lib/segmentSort'

const CHOICES = ['time-asc', 'time-desc', 'date-desc', 'date-asc'] as const

interface SegmentSortSelectProps {
  sort: SegmentSort
  onSort: (sort: SegmentSort) => void
}

/** Sorts a list of times where there are no column headers. */
export function SegmentSortSelect({ sort, onSort }: SegmentSortSelectProps) {
  const { t } = useTranslation()
  return (
    <label className="flex min-w-0 items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400">
      {t('segmentDetail.ownTimes.sort.label')}
      <select
        className="min-h-10 min-w-0 cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-900 px-2 py-1.5 text-neutral-900 dark:text-neutral-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
        value={`${sort.by}-${sort.order}`}
        onChange={event => {
          const [by, order] = event.target.value.split('-') as [SegmentSort['by'], SegmentSort['order']]
          onSort({ by, order })
        }}
      >
        {CHOICES.map(choice => (
          <option key={choice} value={choice}>
            {t(`segmentDetail.ownTimes.sort.${choice}`)}
          </option>
        ))}
      </select>
    </label>
  )
}
