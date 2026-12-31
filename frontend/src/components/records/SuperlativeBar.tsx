import { Link } from 'react-router-dom'
import { categoryLabel, formatBestEffortValue } from '@/lib/bestEffortLabels'
import { fmtDateMedium } from '@/lib/format'
import type { SupportedLanguage } from '@/i18n/languages'
import type { BestEffortRanked } from '@/api/bestEfforts'
import { pickBestPerCategory } from '@/lib/bestEffortRanking'
import { SuspiciousBadge } from '@/components/records/SuspiciousBadge'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

interface SuperlativeBarProps {
  records: BestEffortRanked[]
  language?: SupportedLanguage
}

export function SuperlativeBar({ records, language }: SuperlativeBarProps) {
  const unitFormatters = useUnitFormatters()
  const items = pickBestPerCategory(records.filter(r => r.category.startsWith('sup_')))
  if (items.length === 0) return null

  return (
    <div className="grid gap-3" style={{ gridTemplateColumns: `repeat(${Math.min(items.length, 4)}, minmax(0, 1fr))` }}>
      {items.map(s => (
        <Link
          key={s.id}
          to={`/activities/${s.activity_id}`}
          className="rounded-lg bg-purple-500/5 border border-purple-500/15 p-2.5 hover:border-purple-500/30 transition-colors"
        >
          <div className="text-[10px] text-purple-400 font-medium">
            {categoryLabel(s.category, language)}
            {s.suspicious && <SuspiciousBadge className="ml-1" />}
          </div>
          <div className="text-base font-bold">
            {formatBestEffortValue(s.category, s.elapsed_time_s, s.value_numeric, unitFormatters.options)}
          </div>
          <div className="text-[9px] text-neutral-500 dark:text-neutral-400">{fmtDateMedium(s.achieved_at)}</div>
        </Link>
      ))}
    </div>
  )
}
