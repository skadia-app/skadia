import { useState } from 'react'
import { useUser } from '@/providers/UserProvider'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { readingMetrics, intervalMetrics, isWholeMetric, metricInput, usageMetricLabels } from '@/lib/gearUsageMetrics'
import type { TaskCondition, TaskDefault, MeasurementDefault } from '@/lib/generatedGearSchema'
import { convertUnit, unitLabel } from '@/lib/technicalUnits'
import { NumberField } from '../NumberField'
import { Section, SelectField, grid } from '../editor/fields'
import { fieldClass, inputClass } from '../controls'
import { Add, Name, Values, Remove, useLabels } from './controls'
import { key, put } from './model'

export function Metrics({ value, onChange }: { value?: string[]; onChange: (keys: string[]) => void }) {
  const { t } = useLabels()
  return (
    <Section title={t('workshop.catalog.metrics')}>
      <Values
        options={readingMetrics.map(key => ({ key, name: t(usageMetricLabels[key]) }))}
        value={value}
        onChange={onChange}
      />
    </Section>
  )
}

/** The number a field reports, unless it is empty or its text is no number. */
function numberOf(text: string) {
  return text.trim() && Number.isFinite(Number(text)) ? Number(text) : undefined
}

/** An amount of a metric in the account's units. The typed text stays as it is until the field is left. */
function Amount({
  label,
  metric,
  value,
  onChange,
}: {
  label: string
  metric: string
  value?: number
  onChange: (value: number) => void
}) {
  const { units } = useUser()
  const input = metricInput(metric, units)
  const [typed, setTyped] = useState<string>()
  return (
    <label className={fieldClass}>
      {label}
      <NumberField
        className={inputClass}
        whole={isWholeMetric(metric)}
        value={typed ?? (value ? input.text(value) : '')}
        onChange={next => {
          setTyped(next)
          onChange(numberOf(next) === undefined ? 0 : input.value(next))
        }}
        // Text that is no number stays, so that it can be corrected.
        onBlur={() => (!typed || numberOf(typed) !== undefined) && setTyped(undefined)}
      />
    </label>
  )
}

function Limits({
  conditions,
  onChange,
}: {
  conditions: TaskCondition[]
  onChange: (conditions: TaskCondition[]) => void
}) {
  const { t } = useLabels()
  const { units } = useUser()
  const available = intervalMetrics.filter(metric => !conditions.some(c => c.metric === metric))
  return (
    <>
      {conditions.map(c => {
        const patch = (changes: Partial<TaskCondition>) =>
          onChange(conditions.map(entry => (entry === c ? { ...c, ...changes } : entry)))
        const { unit } = metricInput(c.metric, units)
        return (
          <div key={c.metric} className="space-y-1">
            <div className={grid}>
              <SelectField
                label={t('workshop.catalog.metric')}
                value={c.metric}
                onChange={metric => patch({ metric, limit: 0, lead: undefined })}
              >
                {intervalMetrics
                  .filter(metric => metric === c.metric || available.includes(metric))
                  .map(metric => (
                    <option key={metric} value={metric}>
                      {t(usageMetricLabels[metric])}
                    </option>
                  ))}
              </SelectField>
              <Amount
                label={[t('workshop.catalog.limit'), unit].filter(Boolean).join(' ')}
                metric={c.metric}
                value={c.limit}
                onChange={limit => patch({ limit })}
              />
              <Amount
                label={t('workshop.care.fields.remindBefore', { unit: unit ?? t(`workshop.care.units.${c.metric}`) })}
                metric={c.metric}
                value={c.lead}
                onChange={lead => patch({ lead: Math.round(lead) || undefined })}
              />
            </div>
            <Remove onClick={() => onChange(conditions.filter(other => other !== c))} />
          </div>
        )
      })}
      {available.length > 0 && (
        <Add onClick={() => onChange([...conditions, { metric: available[0], limit: 0 }])}>
          {t('workshop.catalog.addLimit')}
        </Add>
      )}
    </>
  )
}
function Inherited<T extends TaskDefault | MeasurementDefault>({
  options,
  value,
  onChange,
}: {
  options?: T[]
  value: T[]
  onChange: (items: T[]) => void
}) {
  const { t, local } = useLabels()
  const list = options?.filter(item => !value.some(v => v.key === item.key))
  if (!list?.length) return null
  return (
    <SelectField
      label={t('workshop.catalog.customize')}
      value=""
      onChange={id => {
        const selected = list.find(v => v.key === id)
        if (selected) onChange([...value, structuredClone(selected)])
      }}
    >
      <option disabled value="">
        {t('workshop.editor.choose')}
      </option>
      {list.map(v => (
        <option key={v.key} value={v.key}>
          {local(v.labels)}
        </option>
      ))}
    </SelectField>
  )
}
export function Tasks({
  value = [],
  onChange,
  inherited,
}: {
  inherited?: TaskDefault[]
  value?: TaskDefault[]
  onChange: (tasks: TaskDefault[]) => void
}) {
  const { t } = useLabels()
  return (
    <Section title={t('workshop.catalog.tasks')} summary={value.length || undefined}>
      {value.map(task => {
        const patch = (changes: Partial<TaskDefault>) => onChange(put(value, { ...task, ...changes }))
        return (
          <div className="space-y-3 border-b border-neutral-200 pb-2 dark:border-neutral-700" key={task.key}>
            <Name label={t('workshop.catalog.taskName')} value={task.labels} onChange={labels => patch({ labels })} />
            <Limits conditions={task.conditions ?? []} onChange={conditions => patch({ conditions })} />
            <label className={fieldClass}>
              {t('workshop.catalog.warning')}
              <NumberField
                max={99.999999}
                className={inputClass}
                value={String(task.warningPercent ?? '')}
                onChange={percent => patch({ warningPercent: numberOf(percent) })}
              />
            </label>
            <Remove onClick={() => onChange(value.filter(v => v.key !== task.key))} />
          </div>
        )
      })}
      <Inherited value={value} onChange={onChange} options={inherited} />
      <Add
        onClick={() =>
          onChange([...value, { key: key(), labels: { de: '' }, conditions: [{ metric: 'distance_m', limit: 0 }] }])
        }
      >
        {t('workshop.catalog.addTask')}
      </Add>
    </Section>
  )
}
export function Measurements({
  value = [],
  schema,
  onChange,
  inherited,
}: {
  inherited?: MeasurementDefault[]
  schema: EffectiveGearSchema
  value?: MeasurementDefault[]
  onChange: (items: MeasurementDefault[]) => void
}) {
  const { t, label } = useLabels()
  return (
    <Section title={t('workshop.catalog.measurements')} summary={value.length || undefined}>
      {value.map(m => {
        const patch = (changes: Partial<MeasurementDefault>) => onChange(put(value, { ...m, ...changes }))
        const units = schema.unitGroups?.find(u => u.key === m.unitGroup)?.allowedUnits
        return (
          <div key={m.key} className="space-y-3 border-b border-neutral-200 pb-2 dark:border-neutral-700">
            <Name
              label={t('workshop.catalog.measurementName')}
              value={m.labels}
              onChange={labels => patch({ labels })}
            />
            <div className={grid}>
              <SelectField
                label={t('workshop.catalog.unitGroup')}
                value={m.unitGroup}
                onChange={unitGroup =>
                  patch({ unitGroup, unit: schema.unitGroups?.find(u => u.key === unitGroup)?.allowedUnits[0] ?? '' })
                }
              >
                <option disabled value="">
                  {t('workshop.editor.choose')}
                </option>
                {schema.unitGroups?.map(u => (
                  <option key={u.key} value={u.key}>
                    {label(u)}
                  </option>
                ))}
              </SelectField>
              <SelectField
                label={t('unitNumberInput.unit')}
                value={m.unit}
                onChange={unit =>
                  patch({
                    unit,
                    limit: m.limit == null ? undefined : (convertUnit(m.limit, m.unit, unit) ?? undefined),
                  })
                }
              >
                {units?.map(u => (
                  <option key={u} value={u}>
                    {unitLabel(u, t)}
                  </option>
                ))}
              </SelectField>
              <SelectField
                label={t('workshop.catalog.direction')}
                value={m.direction}
                onChange={direction => patch({ direction: direction as MeasurementDefault['direction'] })}
              >
                <option value="increasing">{t('workshop.catalog.increasing')}</option>
                <option value="decreasing">{t('workshop.catalog.decreasing')}</option>
              </SelectField>
              <label className={fieldClass}>
                {t('workshop.catalog.limit')}
                <NumberField
                  signed
                  className={inputClass}
                  value={String(m.limit ?? '')}
                  onChange={limit => patch({ limit: numberOf(limit) })}
                />
              </label>
            </div>
            <Remove onClick={() => onChange(value.filter(v => v.key !== m.key))} />
          </div>
        )
      })}
      <Inherited value={value} onChange={onChange} options={inherited} />
      <Add
        onClick={() =>
          onChange([...value, { key: key(), labels: { de: '' }, unitGroup: '', unit: '', direction: 'increasing' }])
        }
      >
        {t('workshop.catalog.addMeasurement')}
      </Add>
    </Section>
  )
}
