import { AlertCircle } from 'lucide-react'
import { useTranslation } from 'react-i18next'

export function SegmentLoadError({ message, onRetry, busy }: { message: string; onRetry: () => void; busy?: boolean }) {
  const { t } = useTranslation()
  return (
    <div
      role="alert"
      className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-950/30 px-3 py-2 text-sm text-red-800 dark:text-red-200"
    >
      <span className="flex items-center gap-2">
        <AlertCircle className="h-4 w-4 shrink-0" />
        {message}
      </span>
      <button
        type="button"
        onClick={onRetry}
        disabled={busy}
        className="rounded-lg border border-red-300 dark:border-red-700 px-2.5 py-1 text-xs font-medium text-red-800 dark:text-red-200 hover:bg-red-100 dark:hover:bg-red-900/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors cursor-pointer disabled:cursor-wait disabled:opacity-60"
      >
        {t('common.retry')}
      </button>
    </div>
  )
}
