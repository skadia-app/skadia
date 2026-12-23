import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import {
  balanceMetrics,
  type CounterMetric,
  isWholeMetric,
  metricInput,
  formatUsageMetric,
  usageMetricLabels,
} from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { UnitSystem } from '@/lib/units'
import { NumberField } from '../NumberField'
import { partDate } from '../dates'
import { hasRecordedOpening } from './equipmentModel'
import type { EquipmentOpeningValue } from './equipmentTypes'
import { fieldClass, inputClass } from '../controls'

export type OpeningDraft = Partial<Record<CounterMetric, { value: string; estimated: boolean }>>

export function openingValues(draft: OpeningDraft, units: UnitSystem): EquipmentOpeningValue[] {
  return balanceMetrics.flatMap(metric => {
    const entry = draft[metric]
    if (!entry?.value.trim()) return []
    const reading = Number(entry.value)
    const value = Number.isFinite(reading) && reading >= 0 ? metricInput(metric, units).value(entry.value) : NaN
    return [{ metric, value, estimated: entry.estimated }]
  })
}

interface OpeningFieldProps {
  metric: CounterMetric
  /** What the field asks for, where it stands on its own; otherwise the metric. */
  label?: string
  row?: WorkshopRow
  zone?: string
  draft: OpeningDraft
  onChange: (draft: OpeningDraft) => void
}

/** The usage known so far and the day it counts up to. */
export function RecordedOpening({
  metric,
  opening,
  zone = 'UTC',
}: {
  metric: CounterMetric
  opening: { at: string; value: number }
  zone?: string
}) {
  const { t } = useTranslation()
  const formatters = useUnitFormatters()
  return t('workshop.equipment.opening.existing', {
    value: formatUsageMetric(metric, opening.value, formatters),
    date: partDate(opening.at, zone, formatters.options.locale),
  })
}

/** What is known so far, below the field that replaces it. */
export function RecordedOpeningHint({ metric, row, zone }: Pick<OpeningFieldProps, 'metric' | 'row' | 'zone'>) {
  const opening = row?.lifetime[metric]?.opening
  return (
    opening && (
      <p className="text-xs text-neutral-600 dark:text-neutral-400">
        <RecordedOpening metric={metric} opening={opening} zone={zone} />
      </p>
    )
  )
}

/** Usage up to the chosen time in one metric. */
export function OpeningField({ metric, label, row, zone = 'UTC', draft, onChange }: OpeningFieldProps) {
  const { t } = useTranslation()
  const formatters = useUnitFormatters()
  const existing = row?.lifetime[metric]?.opening
  const entry = draft[metric] ?? { value: '', estimated: !!existing?.estimated }
  const { unit } = metricInput(metric, formatters.options.units)
  const name = label ?? t(usageMetricLabels[metric])
  const setEntry = (patch: Partial<typeof entry>) => onChange({ ...draft, [metric]: { ...entry, ...patch } })
  return (
    <div className="space-y-1">
      <UnitField
        label={name}
        unit={unit}
        whole={isWholeMetric(metric)}
        value={entry.value}
        onChange={value => setEntry({ value })}
      />
      <label className="flex items-center gap-2 text-sm">
        <input
          type="checkbox"
          checked={entry.estimated}
          onChange={event => setEntry({ estimated: event.target.checked })}
        />
        {t('workshop.equipment.opening.estimated', { metric: name })}
      </label>
      <RecordedOpeningHint metric={metric} row={row} zone={zone} />
    </div>
  )
}

/** A number with its unit inside the field. */
export function UnitField({
  label,
  unit,
  whole,
  min,
  value,
  onChange,
}: {
  label: string
  unit?: string
  whole?: boolean
  min?: number
  value: string
  onChange: (value: string) => void
}) {
  return (
    <label className={fieldClass}>
      {label}
      <span className="relative block">
        <NumberField
          aria-label={unit ? `${label} (${unit})` : label}
          whole={whole}
          min={min}
          value={value}
          className={`${inputClass} pr-16`}
          onChange={onChange}
        />
        <span
          aria-hidden="true"
          className="pointer-events-none absolute right-3 top-2 text-neutral-500 dark:text-neutral-400"
        >
          {unit}
        </span>
      </span>
    </label>
  )
}

export function EquipmentOpeningFields({
  omit,
  titled,
  ...props
}: Omit<OpeningFieldProps, 'metric' | 'label'> & {
  /** A metric asked for elsewhere. */
  omit?: CounterMetric
  /** The surrounding section already shows the title. */
  titled?: boolean
}) {
  const { t } = useTranslation()
  const { row, zone } = props
  const asked = balanceMetrics.filter(metric => metric !== omit)
  const recorded = asked.filter(metric => hasRecordedOpening(row, metric))
  return (
    <fieldset className="space-y-3">
      <legend className={titled ? 'sr-only' : 'font-medium'}>{t('workshop.equipment.opening.title')}</legend>
      <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.equipment.opening.help')}</p>
      <div className="grid gap-x-6 gap-y-3 sm:grid-cols-2">
        {asked
          .filter(metric => !recorded.includes(metric))
          .map(metric => (
            <OpeningField key={metric} metric={metric} {...props} />
          ))}
      </div>
      <RecordedOpeningsNote row={row} metrics={recorded} zone={zone} />
    </fieldset>
  )
}

interface RecordedProps {
  row?: WorkshopRow
  metrics: readonly CounterMetric[]
  zone?: string
}

/** The usage recorded before, which an editor shows but does not change. */
export function RecordedOpeningsNote(props: RecordedProps) {
  const { t } = useTranslation()
  if (!props.metrics.length) return null
  return (
    <div className="space-y-2 border-t border-neutral-200 pt-3 text-sm dark:border-neutral-800">
      <p className="text-neutral-600 dark:text-neutral-400">{t('workshop.equipment.opening.recorded')}</p>
      <RecordedOpenings {...props} />
    </div>
  )
}

/** The recorded usage of each metric. */
export function RecordedOpenings({ row, metrics, zone }: RecordedProps) {
  const { t } = useTranslation()
  return (
    <dl className="grid gap-3 text-sm sm:grid-cols-2">
      {metrics.map(metric => {
        const opening = row?.lifetime[metric]?.opening
        return (
          opening && (
            <div key={metric} className="min-w-0">
              <dt className="text-xs text-neutral-600 dark:text-neutral-400">{t(usageMetricLabels[metric])}</dt>
              <dd className="font-medium">
                <RecordedOpening metric={metric} opening={opening} zone={zone} />
              </dd>
            </div>
          )
        )
      })}
    </dl>
  )
}
