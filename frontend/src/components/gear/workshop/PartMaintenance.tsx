import { AlertCircle, CalendarClock, Check, Gauge, Pencil, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatWorkshopRatio } from './format'
import { type WorkshopPartMaintenance, type WorkshopPartTask, type WorkshopPartTaskState } from './partPresentation'
import { inlineLinkClass } from './controls'
import { careTone } from './maintenance/careTone'
import type { Attention } from './maintenance/noticeState'

const levels: Record<WorkshopPartTaskState, Attention> = {
  upcoming: 'none',
  warning: 'soon',
  due: 'due',
  overdue: 'due',
  unknown: 'clarify',
  measurement: 'due',
}

export interface PartMaintenanceProps {
  value?: WorkshopPartMaintenance
  /** Plans maintenance; offered beside the heading of the opened part. */
  onCreate?: () => void
  /** Records work or a reading for one task; links appear below its bar. */
  onRecord?: (task: WorkshopPartTask) => void
  /** Edits the interval or measurement series behind one task. */
  onEdit?: (task: WorkshopPartTask) => void
  /** Shows a heading with the add action above the tasks. */
  heading?: boolean
}

export function PartMaintenance({ value, onCreate, onRecord, onEdit, heading = false }: PartMaintenanceProps) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  if (!value) return null
  const actionable = (task: WorkshopPartTask) => task.kind !== 'rotation'
  return (
    <div className="space-y-1.5 text-xs">
      {heading && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="text-sm font-semibold">{t('workshop.care.title')}</h3>
          {onCreate && (
            <button
              type="button"
              onClick={onCreate}
              className={`inline-flex items-center gap-1 text-sm ${inlineLinkClass}`}
            >
              <Plus className="size-4" aria-hidden="true" />
              {t('workshop.care.actions.addTask')}
            </button>
          )}
        </div>
      )}
      {value.tasks.map(task => {
        const Icon = task.state === 'measurement' ? Gauge : task.state === 'upcoming' ? CalendarClock : AlertCircle
        const percent =
          task.ratio !== undefined && Number.isFinite(task.ratio) ? Math.min(1, Math.max(0, task.ratio)) : undefined
        const state = t(`workshop.parts.taskState.${task.state}`)
        return (
          <div key={task.id} className="min-w-0 space-y-1 py-1">
            <div className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5">
              <div className="min-w-0">
                {task.onOpen ? (
                  <button
                    type="button"
                    className="cursor-pointer rounded text-start font-semibold hover:underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                    onClick={task.onOpen}
                  >
                    {task.label}
                  </button>
                ) : (
                  <span className="font-semibold">{task.label}</span>
                )}
                {task.interval && (
                  <span className="ms-1 text-neutral-500 dark:text-neutral-400">· {task.interval}</span>
                )}
              </div>
              <span className={`inline-flex items-center gap-1 font-semibold ${careTone[levels[task.state]].text}`}>
                <Icon className="size-3 shrink-0" aria-hidden="true" />
                {task.detail || state}
              </span>
            </div>
            {task.when && <p className="text-neutral-600 dark:text-neutral-400">{task.when}</p>}
            {percent !== undefined && task.ratio !== undefined && (
              <div
                className="h-1.5 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800"
                role="progressbar"
                aria-label={task.label}
                aria-valuenow={percent * 100}
                aria-valuetext={t('workshop.parts.progress', { value: formatWorkshopRatio(task.ratio, units), state })}
              >
                <div
                  className={`h-full rounded-full ${careTone[levels[task.state]].bar}`}
                  style={{ width: `${percent * 100}%` }}
                />
              </div>
            )}
            {actionable(task) && (onRecord || onEdit) && (
              <div className="flex flex-wrap items-center justify-between gap-2 ps-0.5">
                {onRecord && (
                  <button
                    type="button"
                    className={`inline-flex items-center gap-1 ${inlineLinkClass}`}
                    aria-label={t(
                      task.kind === 'measurement' ? 'workshop.parts.recordReadingFor' : 'workshop.parts.recordFor',
                      { name: task.label },
                    )}
                    onClick={() => onRecord(task)}
                  >
                    <Check className="size-3.5" aria-hidden="true" />
                    {t(
                      task.kind === 'measurement'
                        ? 'workshop.care.actions.addReading'
                        : 'workshop.care.actions.addWork',
                    )}
                  </button>
                )}
                {onEdit && (
                  <button
                    type="button"
                    className="inline-flex cursor-pointer items-center gap-1 rounded text-neutral-600 hover:text-neutral-900 hover:underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:text-neutral-400 dark:hover:text-neutral-100"
                    aria-label={t('workshop.parts.editFor', { name: task.label })}
                    onClick={() => onEdit(task)}
                  >
                    <Pencil className="size-3.5" aria-hidden="true" />
                    {t('workshop.parts.actions.edit')}
                  </button>
                )}
              </div>
            )}
          </div>
        )
      })}
      {/* A list leaves this out: most parts need no plan, and repeating it would hide what is due. */}
      {heading && (value.hasRecurring === false || (value.hasRecurring === undefined && !value.tasks.length)) && (
        <p className="text-neutral-500 dark:text-neutral-400">{t('workshop.parts.noInterval')}</p>
      )}
    </div>
  )
}
