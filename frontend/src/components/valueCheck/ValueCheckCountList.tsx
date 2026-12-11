import { useTranslation } from 'react-i18next'
import type { ValueCheckJobCounts } from '@/api/valueCheck'
import { valueCheckCountLines } from '@/lib/valueCheckCounts'
import { cn } from '@/lib/utils'

/**
 * Counts of a value re-check (preview or finished run), shared by the
 * Workshop and the device-rule dialogs: the total first, its "davon" parts
 * indented, then resets and new hints, the hint state as a muted line. Only
 * non-zero lines; renders nothing when all are zero.
 */
export function ValueCheckCountList({ counts, className }: { counts: ValueCheckJobCounts; className?: string }) {
  const { t } = useTranslation()
  const lines = valueCheckCountLines(counts)
  if (lines.length === 0) return null
  return (
    <ul className={cn('space-y-1', className)}>
      {lines.map(line => (
        <li
          key={line.key}
          className={cn(
            line.indent && 'pl-4',
            line.muted ? 'text-neutral-500 dark:text-neutral-500' : 'text-neutral-700 dark:text-neutral-300',
          )}
        >
          {t(`valueCheck.run.count.${line.key}`, { count: line.count })}
        </li>
      ))}
    </ul>
  )
}
