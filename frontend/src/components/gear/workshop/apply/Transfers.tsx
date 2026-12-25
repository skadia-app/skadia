import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { Attribute } from '@/lib/generatedGearSchema'
import { optionSetOptions } from '@/lib/gearSchemaHelpers'
import { unitLabel } from '@/lib/technicalUnits'
import { parseLegacyId } from '../legacyReference'
import { Choice, SelectField, rowTitle } from '../editor/fields'
import { fieldClass, inputClass, mutedClass } from '../controls'
import { fieldValueText } from '../partFields'
import { useLabels } from '../catalog/controls'
import { careRule } from '../maintenance/conditionText'
import { workshopDay, partDate } from '../dates'
import type { Decisions, Rule, Series } from './types'
import {
  confirmationOf,
  type TransferResult,
  type Decision,
  type TaskDecision,
  type MeasureDecision,
  type Origin,
} from './transfer'
import { fmtNumber } from '@/lib/format'

interface TransferProps {
  result: TransferResult
  value: Decisions
  onChange: (value: Decisions) => void
  integrated?: boolean
}
/** Whether there is anything to take over or to decide for the part. */
export function hasTransfers({ input, fields, tasks, series, omitted }: TransferResult, integrated = false) {
  const priorFields = fields.some(f => f.options.some(o => o.origin === 'prior'))
  return (
    !!tasks.length ||
    !!series.length ||
    fields.some(f => f.options.some(o => o.enabled && o.origin !== 'current')) ||
    !!omitted.length ||
    Object.keys(input.slot?.attributeDefaults ?? {}).length > 0 ||
    (!integrated && priorFields)
  )
}
export function Transfers({ result, value, onChange, integrated = false }: TransferProps) {
  const { t, language, label, local } = useLabels()
  const formatters = useUnitFormatters()
  const { input, fields, tasks, series, omitted } = result
  const { existing, source, schema, slot, template, identity } = input
  const name = existing ? rowTitle(existing) : identity.name
  const target = name || t('workshop.apply.newPart')
  const sourceNames: Record<Origin, string> = {
    current: t('workshop.apply.current', { name: target }),
    prior: source ? rowTitle(source) : '',
    template: local(input.slotTemplate?.labels) || local(template?.labels) || t('workshop.catalog.templates'),
    type: label(schema.componentTypes?.find(v => v.key === identity.typeKey) ?? { labelDe: t('gearPages.form.type') }),
  }
  function formatTime(at: string) {
    if (!Number.isFinite(Date.parse(at))) return t('workshop.editor.errors.time')
    return partDate(at, input.zone, language, true)
  }
  function number(n: number) {
    return fmtNumber(n, { maximumFractionDigits: 8 }, language)
  }
  const fieldText = (field: Attribute, value: unknown) =>
    fieldValueText(value, field, key => optionSetOptions(schema, key), t, language)
  function ruleText(rule: Rule) {
    return [rule.name, careRule(rule, formatters, t)].filter(Boolean).join(' · ')
  }
  function seriesText(s: Series) {
    return [
      s.name,
      s.limit != null ? (s.direction === 'increasing' ? '≥ ' : '≤ ') + number(s.limit) : '',
      unitLabel(s.unit, t),
    ]
      .filter(Boolean)
      .join(' ')
  }
  function changeSource(changes: Partial<Decisions>) {
    onChange({ ...value, ...changes, choices: undefined, links: undefined, matches: undefined, confirmed: undefined })
  }
  function choose(id: string, choice: string) {
    onChange({ ...value, choices: { ...value.choices, [id]: choice } })
  }
  function renderDecision<T>(item: Decision<T>, text: (v: T) => string) {
    const enabled = item.options.filter(o => o.enabled)
    if (!enabled.some(o => o.origin !== 'current')) return null
    return (
      <>
        <dl className="space-y-1">
          {enabled.map(o => (
            <div key={o.origin} className="grid gap-x-3 sm:grid-cols-[minmax(7rem,1fr)_2fr]">
              <dt className={mutedClass}>{sourceNames[o.origin]}</dt>
              <dd>{text(o.value)}</dd>
            </div>
          ))}
        </dl>
        <SelectField
          label={t('workshop.apply.use', { name: item.name })}
          value={item.choice}
          onChange={choice => choose(item.id, choice)}
        >
          <option disabled value="">
            {t('workshop.apply.chooseSource')}
          </option>
          {enabled.map(o => (
            <option key={o.origin} value={o.origin}>
              {sourceNames[o.origin]}
            </option>
          ))}
          <option value="none">{t('workshop.apply.none')}</option>
        </SelectField>
      </>
    )
  }
  function confirm(item: TaskDecision | MeasureDecision) {
    if (!item.replace) return null
    if (
      ('incompatible' in item && item.incompatible) ||
      ('match' in item &&
        (item.match?.unknownStart || (!!item.match && !item.match.operationId && !parseLegacyId(item.match.id))))
    )
      return <p role="alert">{t('workshop.apply.incompatible')}</p>
    const confirmation = confirmationOf(item)
    return (
      <Choice
        checked={!!value.confirmed?.includes(confirmation)}
        onChange={checked =>
          onChange({
            ...value,
            confirmed: checked
              ? [...(value.confirmed ?? []), confirmation]
              : value.confirmed?.filter(key => key !== confirmation),
          })
        }
      >
        {t('workshop.apply.replace', { name: item.name })}
      </Choice>
    )
  }
  const has = (origin: Origin) => tasks.some(task => task.options.some(o => o.origin === origin))
  const templateFields = Object.keys(slot?.attributeDefaults ?? {}).length > 0
  const priorFields = fields.filter(f => f.options.some(o => o.origin === 'prior'))
  const showFields = fields.filter(f => f.options.some(o => o.enabled && o.origin !== 'current'))
  const showTasks = tasks.filter(f => f.options.some(o => o.enabled && o.origin !== 'current'))
  if (!hasTransfers(result, integrated)) return null
  return (
    <div className="min-w-0 space-y-3 border-t border-neutral-200 pt-3 dark:border-neutral-700">
      <h4 className="font-semibold">
        {name ? t('workshop.apply.defaults', { name }) : t('workshop.apply.defaultsNew')}
      </h4>
      {source && <p className={mutedClass}>{t('workshop.apply.prior', { name: rowTitle(source) })}</p>}
      <div>
        {templateFields && (
          <Choice checked={result.templateFields} onChange={templateFields => changeSource({ templateFields })}>
            {t('workshop.apply.templateFields')}
          </Choice>
        )}
        {!integrated &&
          priorFields.map(f => (
            <Choice
              key={f.id}
              checked={value.sourceFields?.includes(f.field.key) ?? false}
              onChange={active =>
                changeSource({
                  sourceFields: active
                    ? [...(value.sourceFields ?? []), f.field.key]
                    : value.sourceFields?.filter(k => k !== f.field.key),
                })
              }
            >
              {t('workshop.apply.takeField', { name: f.name })}
            </Choice>
          ))}
        {!integrated && (has('prior') || result.links.length > 0) && (
          <Choice checked={result.priorTasks} onChange={priorTasks => changeSource({ priorTasks })}>
            {t('workshop.editor.copyIntervals')}
          </Choice>
        )}
        {has('template') && (
          <Choice checked={result.templateTasks} onChange={templateTasks => changeSource({ templateTasks })}>
            {t('workshop.apply.templateTasks')}
          </Choice>
        )}
        {has('type') && (
          <Choice checked={result.typeTasks} onChange={typeTasks => changeSource({ typeTasks })}>
            {t('workshop.apply.typeTasks')}
          </Choice>
        )}
        {!!series.length && (
          <Choice checked={result.measurements} onChange={measurements => changeSource({ measurements })}>
            {t('workshop.apply.measurements')}
          </Choice>
        )}
      </div>
      {showFields.map(f => (
        <div key={f.id} className="space-y-2">
          {renderDecision(f, v => fieldText(f.field, v))}
        </div>
      ))}
      {result.links.map(({ task, options }) => (
        <SelectField
          key={task.id}
          label={t('workshop.apply.match', { name: task.name })}
          value={value.links?.[task.id] ?? ''}
          onChange={link =>
            onChange({
              ...value,
              links: { ...value.links, [task.id]: link },
              choices: undefined,
              matches: undefined,
              confirmed: undefined,
            })
          }
        >
          <option disabled value="">
            {t('workshop.apply.resolve')}
          </option>
          <option value="new">{t('workshop.apply.newTask')}</option>
          {options.map(o => (
            <option key={o.key} value={o.key}>
              {ruleText(o)}
            </option>
          ))}
          <option value="none">{t('workshop.apply.none')}</option>
        </SelectField>
      ))}
      {showTasks.map(item => {
        const active = item.choice && item.choice !== 'none'
        const since =
          existing?.care?.tasks?.find(t => t.id === item.match?.id)?.since ?? item.match?.start ?? item.start
        const adds = active && !item.match && item.choice !== 'current'
        return (
          <div key={item.id} className="space-y-2 border-t border-neutral-200 pt-2 dark:border-neutral-700">
            {!!item.possible?.length && item.choice !== 'none' && (
              <SelectField
                label={t('workshop.apply.match', { name: item.name })}
                value={value.matches?.[item.id] ?? ''}
                onChange={match =>
                  onChange({
                    ...value,
                    matches: { ...value.matches, [item.id]: match },
                    choices: { ...value.choices, [item.id]: '' },
                  })
                }
              >
                <option value="" disabled>
                  {t('workshop.apply.resolve')}
                </option>
                <option value="new">{t('workshop.apply.newTask')}</option>
                {item.possible.map(task => (
                  <option key={task.id} value={task.id}>
                    {ruleText(task)}
                  </option>
                ))}
              </SelectField>
            )}
            {renderDecision(item, ruleText)}
            {adds && (
              <label className={fieldClass}>
                <span>{t('workshop.apply.lastDone', { name: item.name })}</span>
                <input
                  type="date"
                  className={inputClass}
                  max={workshopDay(input.zone, new Date(input.at))}
                  value={value.lastDone?.[item.id] ?? ''}
                  onChange={event =>
                    onChange({ ...value, lastDone: { ...value.lastDone, [item.id]: event.target.value } })
                  }
                />
              </label>
            )}
            {active && (
              <p className={mutedClass}>
                {t(since ? 'workshop.apply.since' : 'workshop.apply.start', { time: formatTime(since ?? input.at) })}
              </p>
            )}
            {confirm(item)}
          </div>
        )
      })}
      {result.measurements &&
        series.map(item => (
          <div key={item.id} className="space-y-2">
            {renderDecision(item, seriesText)}
            {confirm(item)}
          </div>
        ))}
      {!!omitted.length && <p className={mutedClass}>{t('workshop.apply.omitted', { names: omitted.join(', ') })}</p>}
      {result.blocked && (
        <p role="alert" tabIndex={-1} className="text-sm text-rose-700 dark:text-rose-300">
          {t('workshop.apply.errors.defaults')}
        </p>
      )}
    </div>
  )
}
