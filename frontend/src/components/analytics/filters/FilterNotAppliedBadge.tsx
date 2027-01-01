import { useTranslation } from 'react-i18next'
import { activeFilterCount, useAnalyticsFilters } from '@/lib/analyticsFilters'
import { cn } from '@/lib/utils'

/** Says that the page filter does not narrow what it stands at. See FilterNotes. */
export default function FilterNotAppliedBadge({ className }: { className?: string }) {
  const { t } = useTranslation()
  const { filters } = useAnalyticsFilters()

  if (activeFilterCount(filters) === 0) return null

  function handleClick() {
    // Open a collapsed filter panel before scrolling to it.
    window.dispatchEvent(new CustomEvent('analytics:open-filter-panel'))
    const panel = document.getElementById('analytics-filter-panel')
    panel?.scrollIntoView({ behavior: 'smooth' })
    panel?.focus({ preventScroll: true })
  }

  return (
    <button
      type="button"
      onClick={handleClick}
      className={cn(
        'inline-flex items-center max-w-full text-left px-2 py-0.5 rounded-lg border text-xs font-medium cursor-pointer bg-neutral-50 dark:bg-neutral-800/50 border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
        className,
      )}
    >
      {t('analyticsPage.filters.notAppliedHere')}
      <span className="sr-only">, {t('analyticsPage.filters.openFilters')}</span>
    </button>
  )
}
