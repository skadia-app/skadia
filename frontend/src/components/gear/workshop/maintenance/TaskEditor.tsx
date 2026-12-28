import { Trash2 } from 'lucide-react'
import { type ReactNode, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { intervalMetrics, isWholeMetric, metricInput } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { NumberField } from '../NumberField'
import { parseLegacyId } from '../legacyReference'
import { ChangeTime, type ChangeTimeValue } from '../ChangeTime'
import { recordedTime } from '../activityAnchors'
import { keptTime, resolveChangeTime } from '../changeTimeValue'
import { isWorkshopDay } from '../dates'
import { editTargetOf, serviceForEdit } from '../operationEdit'
import { careService, taskStartOrigin, type TaskMode } from './commands'
import { defaultWarningPercent, reminderLead, validCareCondition, warningPercent } from './condition'
import { dueRule, reminderRule } from './conditionText'
import { CareForm, fieldClass, inputClass, linkButtonClass, linkClass, mutedClass } from '../controls'
import { OpeningShareFields, openingShares, shareChanges, validShares, type ShareInput } from './OpeningShareFields'
import type { CareEditorRecords } from './useCareEditorRecords'
import { type CareChange, type CareRow, type MaintenanceProps } from './types'
import type { CareMetric, MaintenanceCondition, ServiceTask } from '@/api/workshop'

interface ConditionDraft {
  id: string
  metric: CareMetric
  limit: string
  /** The reminder as typed; unset while it follows the stored rule. */
  lead?: string
  original?: MaintenanceCondition
}

interface TaskEditorProps extends Pick<MaintenanceProps, 'zone'>, CareEditorRecords {
  row: CareRow
  task?: ServiceTask
  /** The editor was opened to settle the start and earlier usage of `task`. */
  clarify?: boolean
  sharesPending?: ReactNode
  /** Leaves the form for the removal of the task. */
  onDelete?: (task: ServiceTask) => void
  onReview: (changes: CareChange[]) => void
  onClose: () => void
}

export function TaskEditor({
  row,
  task,
  clarify,
  zone,
  operations,
  operation,
  drifts,
  activities,
  sharesPending,
  onDelete,
  onReview,
  onClose,
}: TaskEditorProps) {
  const { t } = useTranslation()
  const formatters = useUnitFormatters()
  const { units } = formatters.options
  const target = operation ? editTargetOf(operation) : row.target
  const [shareInput, setShareInput] = useState<ShareInput>({})
  const [name, setName] = useState(task?.name ?? '')
  const [mode, setMode] = useState<TaskMode>(task?.date ? 'fixedDate' : task?.oneOff ? 'oneOff' : 'recurring')
  const [date, setDate] = useState(task?.date ?? '')
  const [leadDays, setLeadDays] = useState(task?.leadDays?.toString() ?? '')
  const silent = task?.warningPercent === 0 && !task.conditions?.some(condition => condition.lead)
  const [warnings, setWarnings] = useState(!silent)
  const [originalAt] = useState(() => (task && !task.unknownStart ? task.start : undefined))
  // An open start is only settled deliberately, never by saving another field.
  const [unknownStart, setUnknownStart] = useState(!!task?.unknownStart && !clarify)
  const [start, setStart] = useState<ChangeTimeValue>({
    mode: originalAt ? 'original' : task?.unknownStart ? 'dateOnly' : 'now',
  })
  const [conditions, setConditions] = useState<ConditionDraft[]>(() =>
    task?.conditions?.length
      ? task.conditions.map(c => ({
          id: c.metric,
          metric: c.metric,
          original: c,
          limit: metricInput(c.metric, units).text(c.limit),
        }))
      : [{ id: 'initial', metric: 'distance_m', limit: '' }],
  )
  const taskZone = task?.zone ?? zone
  const timeContext = { zone: taskZone, activities, original: originalAt ? { at: originalAt } : undefined }
  const openStart = unknownStart && mode !== 'fixedDate' ? task?.start : undefined
  const resolveStart = () =>
    openStart ? ({ ok: true, at: openStart } as const) : resolveChangeTime(start, timeContext)
  const time = resolveStart()
  const recorded = operation && recordedTime({ at: operation.at, operationId: operation.id }, operations, drifts)
  // The default start is only the moment of saving, which says nothing about when the part came into use.
  const keepsStart = start.mode === (originalAt ? 'original' : 'now') && !task?.unknownStart
  const origin = taskStartOrigin(openStart || keepsStart ? (task ?? 'default') : 'stated', mode)
  const free = intervalMetrics.filter(metric => !conditions.some(condition => condition.metric === metric))
  // A reminder nobody touched keeps following the percentage the task was stored with.
  const share = silent ? defaultWarningPercent : warningPercent(task?.warningPercent)
  const fixed = mode === 'fixedDate'
  const limits = conditions.map(({ metric, limit, original }) => ({
    metric,
    limit: metricInput(metric, units).value(limit, original?.metric === metric ? original.limit : undefined),
    lead: original?.metric === metric ? original.lead : undefined,
  }))
  const leads = conditions.map(({ metric, lead }, index) =>
    lead === undefined ? reminderLead(limits[index], share) : Math.round(metricInput(metric, units).value(lead)),
  )
  // Once one limit goes without a reminder, the percentage no longer fits the others: they state their own.
  const separate = conditions.some(({ lead }) => lead !== undefined && !Number(lead))
  const warningShare = !warnings || separate ? 0 : share
  const converted = limits.map((limit, index) => ({
    ...limit,
    lead: !warnings
      ? undefined
      : separate || conditions[index].lead !== undefined
        ? leads[index] || undefined
        : limit.lead,
  }))
  const validLead = ({ lead }: ConditionDraft, index: number) =>
    !warnings || !Number(lead) || (leads[index] > 0 && leads[index] < limits[index].limit)
  const validRule = converted.every(validCareCondition) && conditions.every(validLead)
  const sharesSince = (since?: string) =>
    openingShares({ row, conditions: fixed ? [] : converted, since, units, operations }, shareInput)
  const shares = sharesSince(time.ok ? time.at : undefined)
  function problem() {
    if (!name.trim()) return t('workshop.editor.errors.name')
    if (fixed && !isWorkshopDay(date)) return t('workshop.care.problems.deadline')
    if (fixed && !(Number.isSafeInteger(Number(leadDays)) && Number(leadDays) >= 0))
      return t('workshop.care.problems.leadDays')
    if (!fixed && !converted.every(({ metric, limit }) => validCareCondition({ metric, limit })))
      return t('workshop.care.problems.limit')
    if (!fixed && !validRule) return t('workshop.care.problems.reminder')
    if (!time.ok) return t('workshop.editor.errors.time')
    if (!validShares(shares)) return t('workshop.care.problems.share')
  }
  const editCondition = (id: string, patch: Partial<ConditionDraft>) =>
    setConditions(items => items.map(item => (item.id === id ? { ...item, ...patch } : item)))

  return (
    <CareForm
      onClose={onClose}
      problem={problem()}
      onSubmit={event => {
        event.preventDefault()
        const confirmed = resolveStart()
        if (problem() || !confirmed.ok) return
        const confirmedShares = sharesSince(confirmed.at)
        if (!validShares(confirmedShares)) return
        const effective = recorded ? keptTime(recorded) : ({ ok: true, at: task?.start ?? confirmed.at } as const)
        onReview([
          careService(
            target,
            effective,
            {
              task: {
                name: name.trim(),
                key: task?.key,
                zone: taskZone,
                start: confirmed.at,
                ...origin,
                oneOff: mode !== 'recurring',
                ...(fixed
                  ? { date, leadDays: Number(leadDays) }
                  : {
                      conditions: converted,
                      warningPercent: warningShare === defaultWarningPercent ? undefined : warningShare,
                    }),
              },
              legacy: serviceForEdit(operation)?.legacy ?? (task && parseLegacyId(task.id)),
            },
            task ? { supersedes: task.operationId } : { ref: 'serviceTask' },
          ),
          ...shareChanges(target, confirmed.at, confirmedShares),
        ])
      }}
    >
      {recorded?.drifted && <p className={mutedClass}>{t('workshop.history.correction.detachDriftedAnchor')}</p>}
      <label className={fieldClass}>
        {t('workshop.care.fields.name')}
        <input className={inputClass} required value={name} onChange={event => setName(event.target.value)} />
      </label>
      <label className={fieldClass}>
        {t('workshop.care.fields.taskType')}
        <select className={inputClass} value={mode} onChange={event => setMode(event.target.value as TaskMode)}>
          <option value="recurring">{t('workshop.care.fields.recurring')}</option>
          <option value="oneOff">{t('workshop.care.fields.oneOff')}</option>
          <option value="fixedDate">{t('workshop.care.fields.fixedDate')}</option>
        </select>
      </label>
      <div className="space-y-1">
        <p className="text-sm font-medium">{t('workshop.care.fields.start')}</p>
        {task?.unknownStart && !fixed && (
          <>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                className="accent-accent-DEFAULT"
                checked={unknownStart}
                onChange={event => setUnknownStart(event.target.checked)}
              />
              {t('workshop.care.fields.unknownStart')}
            </label>
            {unknownStart && <p className={mutedClass}>{t('workshop.care.fields.unknownStartHelp')}</p>}
          </>
        )}
        {!openStart && <ChangeTime value={start} onChange={setStart} allowDateOnly {...timeContext} />}
        {!origin.unknownStart &&
          !origin.startStated &&
          mode === 'recurring' &&
          row.target.kind === 'part' &&
          conditions.some(({ metric }) => metric === 'elapsed_days') && (
            <p className={mutedClass}>{t('workshop.care.fields.calendarStart')}</p>
          )}
      </div>
      {fixed ? (
        <div className="grid gap-3 sm:grid-cols-2">
          <label className={fieldClass}>
            {t('workshop.care.fields.deadline')}
            <input
              className={inputClass}
              type="date"
              required
              value={date}
              onChange={event => setDate(event.target.value)}
            />
          </label>
          <label className={fieldClass}>
            {t('workshop.care.fields.leadDays')}
            <NumberField className={inputClass} whole value={leadDays} onChange={setLeadDays} />
          </label>
        </div>
      ) : (
        <>
          <fieldset className="space-y-3">
            <legend className="mb-1 text-sm font-medium">{t('workshop.care.fields.firstLimit')}</legend>
            {conditions.map((condition, index) => {
              const { id, metric, limit, lead } = condition
              const { unit, text } = metricInput(metric, units)
              const shownLead = lead ?? (leads[index] > 0 ? text(leads[index]) : '')
              return (
                <div key={id} className="grid min-w-0 gap-2 border-b border-neutral-200 pb-2 dark:border-neutral-800">
                  <div className="grid gap-2 sm:grid-cols-2">
                    <label className={fieldClass}>
                      {t('workshop.care.fields.metric')}
                      <select
                        className={inputClass}
                        value={metric}
                        onChange={event =>
                          editCondition(id, {
                            metric: event.target.value as CareMetric,
                            limit: '',
                            lead: undefined,
                          })
                        }
                      >
                        {intervalMetrics
                          .filter(key => key === metric || free.includes(key))
                          .map(key => (
                            <option key={key} value={key}>
                              {t(`workshop.care.metrics.${key}`)}
                            </option>
                          ))}
                      </select>
                    </label>
                    <label className={fieldClass}>
                      {t('workshop.care.fields.limitUnit', { unit: unit ?? t(`workshop.care.units.${metric}`) })}
                      <NumberField
                        className={inputClass}
                        required
                        whole={isWholeMetric(metric)}
                        min={isWholeMetric(metric) ? 1 : 0}
                        value={limit}
                        onChange={limit => editCondition(id, { limit })}
                      />
                    </label>
                  </div>
                  {warnings && (
                    <label className={fieldClass}>
                      {t('workshop.care.fields.remindBefore', { unit: unit ?? t(`workshop.care.units.${metric}`) })}
                      <NumberField
                        className={inputClass}
                        whole={isWholeMetric(metric)}
                        value={shownLead}
                        onChange={lead => editCondition(id, { lead })}
                      />
                    </label>
                  )}
                  {conditions.length > 1 && (
                    <button
                      type="button"
                      data-edits
                      className={`${linkClass} justify-self-start`}
                      onClick={() => setConditions(items => items.filter(item => item.id !== id))}
                    >
                      {t('workshop.care.actions.removeCondition')}
                    </button>
                  )}
                </div>
              )
            })}
            {!!free.length && (
              <button
                type="button"
                className={linkClass}
                onClick={() =>
                  setConditions(items => [...items, { id: crypto.randomUUID(), metric: free[0], limit: '' }])
                }
              >
                {t('workshop.care.actions.addCondition')}
              </button>
            )}
          </fieldset>
          <label className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              className="accent-accent-DEFAULT"
              checked={warnings}
              onChange={event => setWarnings(event.target.checked)}
            />
            {t('workshop.care.fields.warning')}
          </label>
          {validRule && (
            <p className={mutedClass}>
              {[dueRule(converted, formatters, t), reminderRule(converted, warningShare, formatters, t)].join('. ')}
            </p>
          )}
          <OpeningShareFields
            shares={shares}
            units={units}
            open={clarify}
            pending={sharesPending}
            onChange={(metric, value) => setShareInput(fields => ({ ...fields, [metric]: value }))}
          />
        </>
      )}
      {task && onDelete && (
        <button type="button" className={linkButtonClass} onClick={() => onDelete(task)}>
          <Trash2 className="size-4" aria-hidden="true" />
          {t('workshop.care.editor.deleteTask')}
        </button>
      )}
    </CareForm>
  )
}
