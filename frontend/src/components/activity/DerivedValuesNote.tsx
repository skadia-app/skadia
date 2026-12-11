import { Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import type { ValueCheck } from '@/api/valueCheck'

interface Props {
  variant: 'charts' | 'laps'
  valueCheck: ValueCheck | null | undefined
}

// Laps and splits cannot read the derived-fields response header through the
// API client, so the caption follows the metrics whose effective source is
// not the file.
const LAP_METRICS = [
  ['distance', 'distance'],
  ['elevation', 'elevation'],
  ['moving_time', 'movingTime'],
] as const

export function DerivedValuesNote({ variant, valueCheck }: Props) {
  const { t, i18n } = useTranslation()
  if (!valueCheck) return null

  let names: string[]
  if (variant === 'charts') {
    names = valueCheck.derived_fields.map(f => t(`valueCheck.derived.field.${f}`))
  } else {
    names = LAP_METRICS.filter(([key]) => valueCheck[key].effective_source !== 'file').map(([, label]) =>
      t(`valueCheck.metric.${label}`),
    )
  }
  if (names.length === 0) return null

  const fields = new Intl.ListFormat(i18n.language, {
    style: 'long',
    type: 'conjunction',
  }).format(names)
  return (
    <p className="flex items-center gap-1.5 text-xs text-neutral-500 dark:text-neutral-400">
      <Info className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
      <span>{t(`valueCheck.derived.${variant}`, { fields, count: names.length })}</span>
    </p>
  )
}
