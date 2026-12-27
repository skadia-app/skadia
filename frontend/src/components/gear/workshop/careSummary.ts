import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { WorkshopRow, DueState, Notice, TaskForecast, RotationView } from '@/api/workshop'
import { dueRule, measurementLimit, measurementText, remainingText } from './maintenance/conditionText'
import { usePlaceLabel } from './usePlaceLabel'
import { remindsOf, uniqueRows } from './rows'
import { forecastInsufficient, forecastRangeText } from './maintenance/forecastWindow'
import {
  statusLabel,
  type WorkshopPartTask,
  type WorkshopPartTaskState,
  type WorkshopPartMaintenance,
} from './partPresentation'
import { fmtNumber } from '@/lib/format'

const states: Record<DueState | 'wearLimit', WorkshopPartTaskState> = {
  current: 'upcoming',
  dueSoon: 'warning',
  overdue: 'overdue',
  due: 'due',
  unclear: 'unknown',
  completed: 'upcoming',
  wearLimit: 'measurement',
}

function estimateOf(forecast: TaskForecast | undefined) {
  return forecast?.estimated ? { dueAt: forecast.dueAt, dueWindow: forecast.dueWindow, estimated: true } : {}
}

/** Summaries of notices; `zone` is the workshop zone in which estimated days are formatted. */
export function useCareSummary(zone = 'UTC') {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const place = usePlaceLabel()
  const numeric = (value: number) => fmtNumber(value, { maximumFractionDigits: 4 }, units.options.locale)
  function summary(n: Notice): WorkshopPartTask {
    const c = n.task?.conditions?.[n.task.primary] ?? n.rotation
    const m = n.measurement
    const reported = n.task?.reported
    const name = n.name || t('workshop.care.title')
    const result: WorkshopPartTask = {
      id: n.id,
      label: name,
      state: states[n.state],
      kind: n.kind === 'task' ? 'maintenance' : n.kind,
    }
    if (c) {
      result.detail = reported
        ? t(`workshop.care.reported.${reported}`)
        : n.state === 'unclear' || n.state === 'due'
          ? t(`workshop.care.states.${n.state}`)
          : remainingText(c, units, t)
      result.interval = dueRule(n.task?.conditions ?? [c], units, t)
      if (c.limit > 0) result.ratio = c.minimum / c.limit
    } else if (m?.latest) {
      result.detail = t('workshop.care.states.wearLimit')
      // The reading and the limit it reached say what to check.
      result.interval = [
        measurementText(m.latest.value, m.unit, numeric, t),
        m.limit !== undefined && measurementLimit(m, numeric, t),
      ]
        .filter(Boolean)
        .join(' · ')
    } else {
      result.detail = t(`workshop.care.states.${n.state}`)
    }
    if (n.state !== 'due' && n.state !== 'overdue') result.when = forecastRangeText(n, zone, i18n.language, t)
    return result
  }
  /** The part and its place, then the work: "Tyre · Front tire · Inspect". */
  function subject(n: Notice) {
    return [
      n.target.kind === 'part' && n.targetName,
      n.target.kind === 'part' && place(n.position, n.targetName),
      n.name || t('workshop.care.title'),
    ]
      .filter(Boolean)
      .join(' · ')
  }
  function label(n: Notice) {
    return [subject(n), summary(n).detail].filter(Boolean).join(' · ')
  }
  /** The current maintenance of one part or piece of equipment; `active` holds the rotation of each mounted chain. */
  function maintenanceOf(
    row: WorkshopRow,
    active: ReadonlyMap<string | undefined, RotationView> = new Map(),
    open?: (n: Notice) => void,
  ): WorkshopPartMaintenance {
    const tasks: WorkshopPartTask[] = []
    const reminds = remindsOf(row)
    const add = (n: Notice, deadline?: string, forecast?: TaskForecast) => {
      const item = summary(n)
      if (open) item.onOpen = () => open(n)
      if (deadline) item.interval = t('workshop.care.status.deadline', { date: deadline })
      // Without an estimate, say that recent use is too little for one.
      if (!item.when && forecast && forecastInsufficient(forecast) && n.state !== 'due' && n.state !== 'overdue')
        item.when = t('workshop.care.status.insufficientForecast')
      if (!reminds) {
        // The plan stays readable, but nothing in it is due.
        item.state = 'upcoming'
        item.detail = t(statusLabel(row.today.state === 'consumed' ? 'consumed' : 'retired'))
        item.when = undefined
      }
      tasks.push(item)
    }
    const meta = { target: row.target, gearId: row.today.gearId ?? row.today.presumedGearId, targetName: row.name }
    const forecasts = new Map(row.care?.forecasts?.map(f => [f.taskId, f]))
    for (const task of row.care?.tasks ?? []) {
      if (task.state === 'completed') continue
      const definition = row.care?.definitions?.find(d => d.id === task.id)
      const forecast = forecasts.get(task.id)
      add(
        {
          ...meta,
          ...estimateOf(forecast),
          id: task.id,
          name: definition?.name,
          task,
          state: task.state,
          kind: 'task',
        },
        definition?.date,
        forecast,
      )
    }
    for (const measurement of row.care?.measurements ?? []) {
      if (!measurement.warning || !reminds) continue
      const series = row.care?.series?.find(s => s.id === measurement.id)
      add({ ...meta, id: measurement.id, name: series?.name, measurement, state: 'wearLimit', kind: 'measurement' })
    }
    const group = active.get(row.target.id)
    const progress = group?.rows.find(m => m.partId === row.target.id)?.progress
    if (group && progress) {
      const forecast = progress.forecast
      add(
        {
          ...meta,
          ...estimateOf(forecast),
          id: group.id,
          name: group.name || t('workshop.rotation.title'),
          kind: 'rotation',
          state: progress.state ?? 'unclear',
          rotation: { ...progress, id: group.id, target: row.target },
        },
        undefined,
        forecast,
      )
    }
    const hasRecurring = !!progress || row.care?.definitions?.some(d => !d.oneOff) === true
    return { tasks, hasRecurring }
  }
  function parts(rows: readonly WorkshopRow[], rotations: readonly RotationView[], open?: (n: Notice) => void) {
    const active = new Map(rotations.filter(r => r.activePartId && !r.paused).map(r => [r.activePartId, r]))
    return new Map(
      rows.filter(row => row.target.kind === 'part').map(row => [row.target.id, maintenanceOf(row, active, open)]),
    )
  }
  // A mounting filter can bring in other parts. Keep the page rows for a detail still open outside the list.
  function forList(rows: readonly WorkshopRow[], rotations: readonly RotationView[], open: (n: Notice) => void) {
    return (loaded: readonly WorkshopRow[]) => parts(uniqueRows(rows, loaded), rotations, open)
  }
  return { label, maintenanceOf, parts, forList, subject, summary }
}
