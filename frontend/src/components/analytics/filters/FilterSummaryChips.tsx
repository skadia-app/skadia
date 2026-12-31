import { useId } from 'react'
import { useTranslation } from 'react-i18next'

/** The active filters by name, from `useFilterSummary`. */
export default function FilterSummaryChips({ chips }: { chips: string[] }) {
  const { t } = useTranslation()
  const labelId = useId()

  return (
    <>
      <span id={labelId} className="text-xs text-neutral-500 dark:text-neutral-400">
        {t('analyticsPage.summary.active')}
      </span>
      <ul aria-labelledby={labelId} className="flex items-center gap-2 flex-wrap">
        {chips.map((chip, i) => (
          <li
            key={i}
            className="text-xs px-2 py-0.5 rounded-full bg-[var(--color-accent-DEFAULT)]/10 text-[var(--color-accent-DEFAULT)] border border-[var(--color-accent-DEFAULT)]/20"
          >
            {chip}
          </li>
        ))}
      </ul>
    </>
  )
}
