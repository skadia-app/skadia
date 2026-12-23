import { Wrench } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { CareStatus, Forecast, type ListActions, TargetContext, TaskConditions, taskOrigin } from './CareLists'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { usePlaceLabel } from '../usePlaceLabel'
import { remindsOf, targetKey } from '../rows'
import { dueRule } from './conditionText'
import { mutedClass, primaryClass, secondaryClass } from '../controls'
import { attention, isStored, matchesFilter, reminder, type CareState, type Reminder } from './noticeState'
import { careTone } from './careTone'
import { listColumns, listGrid, rowActionsClass, rowClass } from './listLayout'
import { RowActions } from './RowActions'
import type { CareRow } from './types'
import type { DueState, Notice, NoticeFilter, ServiceTask, TaskForecast, TaskStatus } from '@/api/workshop'
import { partDate } from '../dates'

type Section = 'due' | 'clarify' | 'next' | 'stored' | 'completed' | 'retired'

const sections: Record<Section, { heading: string; tone?: string }> = {
  due: { heading: 'workshop.care.filters.due', tone: careTone.due.text },
  clarify: { heading: 'workshop.care.filters.unclear' },
  next: { heading: 'workshop.care.sections.next' },
  stored: { heading: 'workshop.care.sections.stored' },
  completed: { heading: 'workshop.care.states.completed' },
  retired: { heading: 'gearPages.status.retired' },
}

/** Most urgent first within a section. */
const order: CareState[] = ['overdue', 'due', 'wearLimit', 'dueSoon', 'unclear', 'current', 'completed', 'retired']

// Reminders of earlier records come first among the open questions.
const rank = (entry: Reminder) => order.indexOf(entry.state) - (entry.reported ? 0.5 : 0)

/** How much of its limit an entry has used. A deadline without a limit has no share and follows the others. */
function usedShare(entry: TaskEntry | NoticeEntry) {
  const status = 'notice' in entry ? entry.notice.task : entry.status
  const rotation = 'notice' in entry ? entry.notice.rotation : undefined
  const { minimum, limit } = rotation ?? status?.conditions?.[status.primary] ?? { minimum: -1, limit: 1 }
  return limit > 0 ? minimum / limit : -1
}

function dueTime(entry: TaskEntry | NoticeEntry) {
  const dueAt = 'notice' in entry ? entry.notice.dueAt : (entry.status?.dueAt ?? entry.forecast?.dueAt)
  return dueAt ? Date.parse(dueAt) : Number.POSITIVE_INFINITY
}

/** The order of the server's notices: the state, then the share of the limit, then the date. */
function byUrgency(a: TaskEntry | NoticeEntry, b: TaskEntry | NoticeEntry) {
  if (rank(a) !== rank(b)) return rank(a) - rank(b)
  if (usedShare(a) !== usedShare(b)) return usedShare(b) - usedShare(a)
  return dueTime(a) === dueTime(b) ? 0 : dueTime(a) - dueTime(b)
}

interface TaskEntry extends Reminder {
  row: CareRow
  task: ServiceTask
  status?: TaskStatus
  forecast?: TaskForecast
}

interface NoticeEntry extends Reminder {
  notice: Notice
}

function taskEntries(rows: readonly CareRow[]): TaskEntry[] {
  return rows.flatMap(row => {
    const tasks = new Map(row.care?.tasks?.map(task => [task.id, task]))
    const forecasts = new Map(row.care?.forecasts?.map(forecast => [forecast.taskId, forecast]))
    const retired = !remindsOf(row)
    return (row.care?.definitions ?? []).map(task => {
      const status = tasks.get(task.id)
      return {
        row,
        task,
        status,
        state: retired ? 'retired' : (status?.state ?? 'unclear'),
        reported: status?.reported,
        forecast: forecasts.get(task.id),
      }
    })
  })
}

function sectionOf(item: Reminder, stored: boolean): Section {
  if (item.state === 'completed' || item.state === 'retired') return item.state
  if (stored) return 'stored'
  if (item.state === 'unclear') return 'clarify'
  return attention(item) === 'due' ? 'due' : 'next'
}

export function TaskList({
  rows,
  filter,
  matches,
  notices,
  renderNotice,
  complete,
  onShowAll,
  focusId,
  ...props
}: ListActions & {
  rows: readonly CareRow[]
  filter: NoticeFilter
  /** The tasks the server found for the filter. */
  matches?: ReadonlySet<string>
  /** Reminders without a task in `rows`, e.g. wear limits and rotations. */
  notices: readonly Notice[]
  renderNotice: (notice: Notice) => ReactNode
  /** Whether every match is loaded, so that a section can state its size. */
  complete: boolean
  /** Leaves the filter; offered when nothing matches it. */
  onShowAll: () => void
  focusId?: string
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const place = usePlaceLabel(rows)
  const gears = new Map(rows.filter(row => row.target.kind === 'gear').map(row => [row.target.id, row]))
  const entries: (TaskEntry | NoticeEntry)[] = [
    ...notices.map(notice => ({ notice, ...reminder(notice) })),
    ...taskEntries(rows).filter(
      entry => entry.task.id === focusId || (matchesFilter(entry, filter) && (!matches || matches.has(entry.task.id))),
    ),
  ]
  if (!entries.length)
    return (
      <div className="space-y-2">
        <p className={mutedClass}>{t(filter === 'all' ? 'workshop.care.empty.tasks' : 'workshop.care.empty.filter')}</p>
        {filter !== 'all' && (
          <button type="button" className={secondaryClass} onClick={onShowAll}>
            {t('workshop.care.actions.showAll')}
          </button>
        )}
      </div>
    )
  const grouped = new Map<Section, (TaskEntry | NoticeEntry)[]>()
  for (const entry of entries) {
    const section = sectionOf(entry, 'notice' in entry ? !!entry.notice.stored : isStored(entry.row, gears))
    grouped.set(section, [...(grouped.get(section) ?? []), entry])
  }
  const nothingDue = (filter === 'all' || filter === 'open') && !grouped.has('due')
  const dueInStock = grouped.get('stored')?.some(entry => attention(entry) === 'due')
  return (
    <div className={`space-y-5 ${listGrid}`}>
      {nothingDue && (
        <p className="text-sm font-semibold md:col-span-full">
          {t(dueInStock ? 'workshop.care.nothingDueInUse' : 'workshop.care.nothingDue')}
        </p>
      )}
      {(Object.keys(sections) as Section[]).map(section => {
        const listed = grouped.get(section)?.sort(byUrgency)
        const { heading, tone } = sections[section]
        return (
          listed && (
            <section key={section} className={`space-y-1 ${listColumns}`}>
              <h4 className={`text-sm font-semibold md:col-span-full ${tone ?? ''}`}>
                {/* How much is due stands above the list; here the heading only marks it. */}
                {complete && section !== 'due'
                  ? t('workshop.care.stateHeading', { state: t(heading), count: listed.length })
                  : t(heading)}
              </h4>
              <ul
                className={`divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800 ${listColumns}`}
              >
                {listed.map(entry => {
                  if ('notice' in entry)
                    return (
                      <li key={`notice:${entry.notice.id}`} className={rowClass}>
                        {renderNotice(entry.notice)}
                      </li>
                    )
                  const { row, task, status, forecast, state } = entry
                  const gear =
                    row.target.kind === 'gear'
                      ? undefined
                      : gears.get(row.today?.gearId ?? row.today?.presumedGearId ?? '')?.name
                  const due = attention(entry) === 'due'
                  const origin = taskOrigin(task, t)
                  return (
                    <li
                      key={`${targetKey(row.target)}:${task.id}`}
                      data-care-id={task.id}
                      tabIndex={-1}
                      className={rowClass}
                    >
                      <div className="space-y-1">
                        <TargetContext
                          row={row}
                          onTargetSelect={props.onTargetSelect}
                          context={[place(row.today?.position, row.name), gear]}
                        />
                        <p className="font-semibold [overflow-wrap:anywhere]">{task.name}</p>
                        {(task.oneOff || origin) && (
                          <p className={mutedClass}>
                            {[task.oneOff && t('workshop.care.fields.oneOff'), origin].filter(Boolean).join(' · ')}
                          </p>
                        )}
                        {/* The remaining amount already carries the warning; only a bare date needs the state. */}
                        {due && !status?.conditions?.length && <CareStatus state={state as DueState} />}
                      </div>
                      <div className="space-y-2">
                        {(task.conditions?.length ?? 0) > 1 && (
                          <p className={mutedClass}>{dueRule(task.conditions ?? [], units, t)}</p>
                        )}
                        {status && <TaskConditions status={status} resting={state === 'retired'} />}
                        {status?.dueAt && (
                          <p className={mutedClass}>
                            {t('workshop.care.status.deadline', {
                              date: partDate(status.dueAt, task.zone, i18n.language),
                            })}
                          </p>
                        )}
                        {task.unknownStart && !status?.reported && (
                          <p className={mutedClass}>{t('workshop.care.status.unknownStart')}</p>
                        )}
                        {task.invalidDefinition && (
                          <p className={mutedClass}>{t('workshop.care.status.invalidDefinition')}</p>
                        )}
                        {/* A calendar deadline is already shown above, and a due task needs no forecast. */}
                        {forecast && !due && !(status?.dueAt && !forecast.estimated) && (
                          <Forecast forecast={forecast} zone={props.zone} />
                        )}
                      </div>
                      <div className={rowActionsClass}>
                        {!task.invalidDefinition && state !== 'completed' && state !== 'retired' && (
                          <button
                            type="button"
                            className={`h-9 ${due ? primaryClass : secondaryClass}`}
                            aria-label={t('workshop.care.actions.completeFor', { name: task.name })}
                            onClick={() => props.edit({ kind: 'event', target: row.target, taskId: task.id })}
                          >
                            <Wrench className="size-4" aria-hidden="true" />
                            {t('workshop.care.actions.complete')}
                          </button>
                        )}
                        {state === 'unclear' && !task.invalidDefinition && (
                          <button
                            type="button"
                            className={`h-9 ${secondaryClass}`}
                            aria-label={t('workshop.care.actions.clarifyFor', { name: task.name })}
                            onClick={() => props.edit({ kind: 'task', target: row.target, task, clarify: true })}
                          >
                            {t('workshop.care.actions.clarify')}
                          </button>
                        )}
                        <RowActions
                          onEdit={() => props.edit({ kind: 'task', target: row.target, task })}
                          onDelete={() => props.edit({ kind: 'deleteTask', target: row.target, task })}
                        />
                      </div>
                    </li>
                  )
                })}
              </ul>
            </section>
          )
        )
      })}
    </div>
  )
}
