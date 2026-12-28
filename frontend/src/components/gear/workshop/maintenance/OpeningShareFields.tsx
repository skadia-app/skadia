import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopEffects, WorkshopOperation, WorkshopTarget, MaintenanceCondition } from '@/api/workshop'
import { isWholeMetric, metricInput } from '@/lib/gearUsageMetrics'
import type { UnitSystem } from '@/lib/units'
import { NumberField } from '../NumberField'
import { compareChangeInstants } from '../changeTimeValue'
import { editDataOf, editTargetOf, isActiveShareMetric } from '../operationEdit'
import { validShare } from '../openingShare'
import { targetKey } from '../rows'
import { fieldClass, inputClass, mutedClass } from '../controls'
import type { CareChange, CareRow } from './types'

type ShareAmounts = NonNullable<WorkshopEffects['balances']>
type ShareMetric = keyof ShareAmounts

export type ShareInput = Partial<Record<ShareMetric, string>>

interface ShareQuestion {
  row: Pick<CareRow, 'target' | 'lifetime'>
  conditions: readonly MaintenanceCondition[]
  /** The start of the counters; earlier usage is only asked for before the opening balance. */
  since?: string
  units: UnitSystem
  /** The recorded entries, among them the shares confirmed before; missing until they are loaded. */
  operations?: readonly WorkshopOperation[]
}

/** The entry that holds the share confirmed for a metric since an instant; the server allows one. */
function recordedShare(
  target: WorkshopTarget,
  since: string,
  metric: ShareMetric,
  operations?: readonly WorkshopOperation[],
) {
  return operations?.find(op => {
    if (op.kind !== 'share' || targetKey(editTargetOf(op)) !== targetKey(target) || !isActiveShareMetric(op, metric))
      return false
    const data = editDataOf(op)
    return data?.since && compareChangeInstants(data.since, since) === 0 && data.balances?.[metric] !== undefined
  })
}

/** The metrics whose opening balance can contain usage since the start, each with the share as recorded and as entered. */
export function openingShares({ row, conditions, since, units, operations }: ShareQuestion, fields: ShareInput) {
  if (!since) return []
  const metrics = new Set(conditions.map(condition => condition.metric))
  return [...metrics].flatMap(metric => {
    if (metric === 'elapsed_days') return []
    const opening = row.lifetime?.[metric]?.opening
    if (!opening || compareChangeInstants(since, opening.at) >= 0) return []
    const operation = recordedShare(row.target, since, metric, operations)
    const recorded = operation && editDataOf(operation)?.balances?.[metric]
    const input = metricInput(metric, units)
    const text = fields[metric] ?? (recorded === undefined ? '' : input.text(recorded))
    const value = text.trim() ? input.value(text.trim(), recorded, opening.value) : undefined
    return [{ metric, opening, operation, recorded, text, value }]
  })
}

type Shares = ReturnType<typeof openingShares>

/** A recorded share that later entries contradict must not block a change of another one. */
export function validShares(shares: Shares) {
  return shares.every(
    ({ metric, value, recorded, opening }) =>
      value === undefined || value === recorded || validShare(metric, value, opening.value),
  )
}

/** Records the shares that were entered or changed; an empty field keeps what is recorded. */
export function shareChanges(target: WorkshopTarget, since: string, shares: Shares): CareChange[] {
  const planned = new Map<string, { at: string; supersedes?: string; balances: ShareAmounts }>()
  for (const { metric, opening, operation, recorded, value } of shares) {
    if (value === undefined || value === recorded) continue
    const key = operation?.id ?? opening.at
    let change = planned.get(key)
    if (!change) {
      change = {
        at: operation?.at ?? opening.at,
        supersedes: operation?.id,
        balances: { ...(operation && editDataOf(operation)?.balances) },
      }
      planned.set(key, change)
    }
    change.balances[metric] = value
  }
  return [...planned.values()].map(({ at, supersedes, balances }) => ({
    kind: 'share',
    target,
    at,
    supersedes,
    data: { since, balances },
  }))
}

export function OpeningShareFields({
  shares,
  units,
  open,
  pending,
  onChange,
}: {
  shares: Shares
  units: UnitSystem
  /** Shows the fields right away, when they are what the editor was opened for. */
  open?: boolean
  /** Stands in for the fields until the shares confirmed before are known. */
  pending?: ReactNode
  onChange: (metric: ShareMetric, value: string) => void
}) {
  const { t } = useTranslation()
  if (!shares.length) return null
  if (pending) return pending
  return (
    <details className="space-y-2 text-sm" open={open}>
      <summary className="cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
        {t('workshop.care.opening.title')}
      </summary>
      <p className={mutedClass}>{t('workshop.care.opening.help')}</p>
      {shares.map(({ metric, opening, recorded, text }) => {
        const { unit, text: fieldText } = metricInput(metric, units)
        return (
          <label key={metric} className={fieldClass}>
            {unit
              ? t('workshop.care.opening.metricUnit', { metric: t(`workshop.care.metrics.${metric}`), unit })
              : t(`workshop.care.metrics.${metric}`)}
            <NumberField
              className={inputClass}
              whole={isWholeMetric(metric)}
              max={Number(fieldText(Math.max(opening.value, recorded ?? 0)))}
              value={text}
              onChange={value => onChange(metric, value)}
            />
          </label>
        )
      })}
    </details>
  )
}
