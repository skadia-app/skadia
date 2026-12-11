import { useTranslation } from 'react-i18next'
import type { QualityTier } from '@/api/valueCheck'
import { cn } from '@/lib/utils'

// Status badge colours as in the readiness card (green / amber / neutral).
const QUALITY_CLASSES: Record<QualityTier, string> = {
  good: 'bg-green-100 text-green-700 dark:bg-green-900/30 dark:text-green-300',
  fair: 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300',
  poor: 'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400',
}

/** Quality tier of a value candidate as a small pill. */
export function QualityPill({ tier }: { tier: QualityTier }) {
  const { t } = useTranslation()
  return (
    <span
      className={cn(
        'inline-flex items-center whitespace-nowrap px-1.5 py-0.5 rounded text-[10px] font-medium',
        QUALITY_CLASSES[tier],
      )}
    >
      {t(`valueCheck.quality.${tier}`)}
    </span>
  )
}
