import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'

/** Marks a best effort whose value is probably a measurement error. */
export function SuspiciousBadge({ className }: { className?: string }) {
  const { t } = useTranslation()
  return (
    <span
      className={cn(
        'inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded text-[9px] bg-amber-100 dark:bg-amber-500/10 text-amber-700 dark:text-amber-400 border border-amber-300 dark:border-amber-500/20',
        className,
      )}
      title={t('records.suspiciousSensorValueTitle')}
    >
      {t('records.suspicious')}
    </span>
  )
}
