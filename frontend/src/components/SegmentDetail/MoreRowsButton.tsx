import { useTranslation } from 'react-i18next'
import { Spinner } from '@/components/ui/Spinner'

/** Adds rows at the end of a list of times. */
export function MoreRowsButton({ count, onClick, busy }: { count: number; onClick: () => void; busy?: boolean }) {
  const { t } = useTranslation()
  return (
    <button
      type="button"
      // Stays focusable while loading, so that the keyboard does not lose its place.
      onClick={() => !busy && onClick()}
      aria-disabled={busy}
      className="inline-flex items-center gap-2 rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors cursor-pointer aria-disabled:cursor-wait aria-disabled:opacity-60"
    >
      {busy && <Spinner />}
      {t('segmentDetail.ownTimes.more', { count })}
    </button>
  )
}
