import { Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import type { Activity } from '@/api/types'
import { countsInArea } from '@/lib/activityCounting'
import { formatList } from '@/lib/format'
import { COUNTING_AREAS } from '@/lib/ruleCatalog.generated'

export function CountingNote({ activity }: { activity: Activity }) {
  const { t } = useTranslation()
  const excluded = COUNTING_AREAS.filter(area => !countsInArea(activity, area))
  if (excluded.length === 0) return null

  return (
    <p className="flex items-start gap-2 text-sm text-neutral-600 dark:text-neutral-400">
      <Info className="mt-0.5 h-4 w-4 shrink-0" aria-hidden />
      {t('counting.excluded', { areas: formatList(excluded.map(area => t(`counting.areas.${area}.label`))) })}
    </p>
  )
}
