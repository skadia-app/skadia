import { useTranslation } from 'react-i18next'
import { decimalPattern } from '@/lib/decimalInput'
import { balanceMetrics, isWholeMetric, metricInput, usageMetricLabels } from '@/lib/gearUsageMetrics'
import type { UnitSystem } from '@/lib/units'
import { compareChangeInstants } from '../changeTimeValue'
import { Choice, grid, Section, type FieldsProps } from './fields'
import { fieldClass, inputClass } from '../controls'
import { RecordedOpeningHint, RecordedOpeningsNote } from '../equipment/EquipmentOpeningFields'
import { hasRecordedOpening } from '../equipment/equipmentModel'
import { DecimalReading } from '../../inputs/DecimalReading'

export function Balances({
  draft,
  plan,
  update,
  units,
  zone,
}: Pick<FieldsProps, 'draft' | 'plan' | 'update'> & { units: UnitSystem; zone?: string }) {
  const { t } = useTranslation()
  const recorded = plan.isNew ? [] : balanceMetrics.filter(metric => hasRecordedOpening(plan.source, metric))
  const available = balanceMetrics.filter(metric => !recorded.includes(metric))
  const entered = available.filter(key => draft.balances[key])
  const since = plan.source?.at.since
  return (
    <Section
      title={t('workshop.editor.usage')}
      summary={entered
        .map(key => [draft.balances[key], metricInput(key, units).unit].filter(Boolean).join(' '))
        .join(' · ')}
    >
      <div className={grid} data-error="share">
        {available.map(key => {
          const label = t(usageMetricLabels[key])
          const { unit } = metricInput(key, units)
          const whole = isWholeMetric(key)
          return (
            <div key={key} className="space-y-2">
              <label className={fieldClass}>
                <span>
                  {label} {unit && '(' + unit + ')'}
                </span>
                <input
                  inputMode={whole ? 'numeric' : 'decimal'}
                  pattern={whole ? '\\d+' : decimalPattern}
                  className={inputClass}
                  value={draft.balances[key] ?? ''}
                  onChange={e =>
                    update({
                      balances: { ...draft.balances, [key]: e.target.value },
                      shares: { ...draft.shares, [key]: e.target.value ? draft.shares[key] : '' },
                    })
                  }
                />
                {!whole && <DecimalReading text={draft.balances[key]} />}
              </label>
              {!plan.isNew && <RecordedOpeningHint metric={key} row={plan.source} zone={zone} />}
              {!plan.isNew && since && compareChangeInstants(since, plan.at) < 0 && draft.balances[key] && (
                <label className={fieldClass}>
                  <span>{t('workshop.editor.share', { metric: label })}</span>
                  <input
                    inputMode={whole ? 'numeric' : 'decimal'}
                    pattern={whole ? '\\d+' : decimalPattern}
                    className={inputClass}
                    value={draft.shares[key] ?? ''}
                    onChange={e => update({ shares: { ...draft.shares, [key]: e.target.value } })}
                  />
                  {!whole && <DecimalReading text={draft.shares[key]} />}
                </label>
              )}
            </div>
          )
        })}
      </div>
      {available.length > 0 && (
        <Choice checked={draft.estimated} onChange={estimated => update({ estimated })}>
          {t('workshop.editor.estimated')}
        </Choice>
      )}
      <RecordedOpeningsNote row={plan.source} metrics={recorded} zone={zone} />
    </Section>
  )
}
