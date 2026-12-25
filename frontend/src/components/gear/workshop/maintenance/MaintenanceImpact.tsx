import type { WorkshopOperation, MeasurementStatus, ServiceImpact, TaskStatus, WorkshopPreview } from '@/api/workshop'
import { useTranslation } from 'react-i18next'
import { CareStatus, Condition } from './CareLists'
import { nameOf, targetKey } from '../rows'
import { measurementText } from './conditionText'
import { mutedClass } from '../controls'
import { forecastRangeText } from './forecastWindow'
import type { CareRow } from './types'
import { partDate } from '../dates'
import { fmtNumber } from '@/lib/format'

/** Names of tasks and measurement series created in the previewed request, by their new id. */
function plannedNames(operations: readonly WorkshopOperation[] | null | undefined) {
  const names = new Map<string, string>()
  for (const op of operations ?? []) {
    // A new task or series takes the id of the operation that creates it.
    const service = op.kind === 'service' ? (op.data?.service as PlannedService | undefined) : undefined
    const name = service?.task?.name ?? service?.series?.name
    if (name) names.set(op.id, name)
  }
  return names
}

interface PlannedService {
  task?: { name?: string }
  series?: { name?: string }
}

export function MaintenanceImpact({
  impact,
  rows,
  operations,
  names,
  zone = 'UTC',
}: {
  impact?: readonly ServiceImpact[] | null
  rows: readonly CareRow[]
  /** The previewed operations, which name tasks the request creates. */
  operations?: readonly WorkshopOperation[] | null
  /** Names the preview sends for what is not among the rows. */
  names?: WorkshopPreview['names']
  zone?: string
}) {
  const { t, i18n } = useTranslation()
  const byTarget = new Map(rows.map(row => [targetKey(row.target), row]))
  const planned = plannedNames(operations)
  const created = new Map(
    operations?.flatMap(op => (op.data?.identity ? [[op.target.id, op.data.identity] as const] : [])),
  )
  const numbers = (value: number) => fmtNumber(value, { maximumSignificantDigits: 9 }, i18n.language)
  const date = (value: string, timeZone = zone) => partDate(value, timeZone, i18n.language)
  if (!impact?.length) return null
  return (
    <section className="space-y-3">
      <h3 className="text-sm font-medium">{t('workshop.care.impact.title')}</h3>
      {impact.map(change => {
        const row = byTarget.get(targetKey(change.target))
        const heading = row ?? names?.[change.target.id] ?? created.get(change.target.id)
        const tasks = new Map(row?.care?.definitions?.map(task => [task.id, task]))
        const series = new Map(row?.care?.series?.map(item => [item.id, item]))
        const taskChanges = changesById(
          change.before.tasks,
          change.after.tasks,
          change.before.forecasts,
          change.after.forecasts,
        )
        const measurementChanges = changesById(change.before.measurements, change.after.measurements)
        const priorForecasts = new Map(change.before.forecasts?.map(forecast => [forecast.taskId, forecast]))
        const nextForecasts = new Map(change.after.forecasts?.map(forecast => [forecast.taskId, forecast]))
        return (
          <div
            key={targetKey(change.target)}
            className="space-y-2 border-y border-neutral-200 py-2 dark:border-neutral-800"
          >
            {heading && <h4 className="text-sm font-medium">{nameOf(heading)}</h4>}
            {taskChanges.map(({ id, before, after }) => {
              const definition = tasks.get(id)
              return (
                <Comparison<TaskStatus>
                  key={id}
                  label={definition?.name ?? planned.get(id) ?? names?.[id]?.name ?? t('workshop.care.notices.task')}
                  before={before}
                  after={after}
                  render={(task, side) => {
                    const since = task.conditions?.find(condition => condition.since)?.since
                    const forecast = (side === 'before' ? priorForecasts : nextForecasts).get(task.id)
                    const estimate = forecast && forecastRangeText(forecast, zone, i18n.language, t)
                    return (
                      <>
                        <CareStatus state={task.state} />
                        {since && (
                          <p className={mutedClass}>
                            {t('workshop.care.status.calendarSince', { date: date(since, definition?.zone) })}
                          </p>
                        )}
                        {task.dueAt && (
                          <p className={mutedClass}>
                            {t('workshop.care.status.deadline', { date: date(task.dueAt, definition?.zone) })}
                          </p>
                        )}
                        {estimate && <p className={mutedClass}>{estimate}</p>}
                        <ul className="space-y-2">
                          {task.conditions?.map(condition => (
                            <Condition key={condition.metric} value={condition} />
                          ))}
                        </ul>
                      </>
                    )
                  }}
                />
              )
            })}
            {measurementChanges.map(({ id, before, after }) => (
              <Comparison<MeasurementStatus>
                key={id}
                label={series.get(id)?.name ?? planned.get(id) ?? names?.[id]?.name ?? t('workshop.care.fields.series')}
                before={before}
                after={after}
                render={measurement => (
                  <>
                    {measurement.warning && <CareStatus state="wearLimit" />}
                    {measurement.latest ? (
                      <p className={mutedClass}>
                        {measurementText(measurement.latest.value, measurement.unit, numbers, t)}
                      </p>
                    ) : (
                      <p className={mutedClass}>{t('workshop.care.empty.readings')}</p>
                    )}
                  </>
                )}
              />
            ))}
          </div>
        )
      })}
    </section>
  )
}

function changesById<T extends { id: string }>(
  before: T[] | null,
  after: T[] | null,
  forecastsBefore?: ServiceImpact['before']['forecasts'],
  forecastsAfter?: ServiceImpact['after']['forecasts'],
) {
  const prior = new Map(before?.map(item => [item.id, item]))
  const next = new Map(after?.map(item => [item.id, item]))
  const priorForecasts = new Map(forecastsBefore?.map(item => [item.taskId, item]))
  const nextForecasts = new Map(forecastsAfter?.map(item => [item.taskId, item]))
  return [...new Set([...prior.keys(), ...next.keys()])]
    .map(id => ({ id, before: prior.get(id), after: next.get(id) }))
    .filter(
      change =>
        JSON.stringify(change.before) !== JSON.stringify(change.after) ||
        JSON.stringify(priorForecasts.get(change.id)) !== JSON.stringify(nextForecasts.get(change.id)),
    )
}

function Comparison<T>({
  label,
  before,
  after,
  render,
}: {
  label: string
  before?: T
  after?: T
  render: (value: T, side: 'before' | 'after') => React.ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div className="space-y-1">
      <p className="text-sm font-medium">{label}</p>
      <dl className="grid gap-2 sm:grid-cols-2">
        <div className="space-y-1">
          <dt className={mutedClass}>{t('workshop.changes.preview.before')}</dt>
          <dd className="space-y-2">{before ? render(before, 'before') : '—'}</dd>
        </div>
        <div className="space-y-1">
          <dt className={mutedClass}>{t('workshop.changes.preview.after')}</dt>
          <dd className="space-y-2">{after ? render(after, 'after') : t('workshop.changes.preview.removed')}</dd>
        </div>
      </dl>
    </div>
  )
}
