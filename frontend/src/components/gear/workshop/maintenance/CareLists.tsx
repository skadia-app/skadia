import { Check, Clock, Ruler, TriangleAlert } from 'lucide-react'
import type { TFunction } from 'i18next'
import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { parseLegacyId } from '../legacyReference'
import { compareChangeInstants } from '../changeTimeValue'
import { formatChangeInstant, partDate } from '../dates'
import { CertaintyNotes } from '../CertaintyNotes'
import { usePlaceLabel } from '../usePlaceLabel'
import { measurementLimit, measurementText, remainingText } from './conditionText'
import { deletableEvent } from './commands'
import { gearNames, nameOf } from '../rows'
import { forecastInsufficient, forecastRangeText } from './forecastWindow'
import { linkClass, mutedClass, secondaryClass } from '../controls'
import { careTone } from './careTone'
import { useCareRow } from '../useCareRow'
import { workTitle } from './workTitle'
import { listGrid, rowActionsClass, rowClass } from './listLayout'
import { RowActions } from './RowActions'
import { attention, type CareState } from './noticeState'
import type { CareEditor, CareRow } from './types'
import type {
  ConditionStatus,
  MeasurementPoint,
  ServiceEvent,
  ServicePoint,
  TaskForecast,
  TaskStatus,
} from '@/api/workshop'
import { fmtNumber } from '@/lib/format'

const statusIcon = {
  overdue: TriangleAlert,
  due: TriangleAlert,
  wearLimit: TriangleAlert,
  dueSoon: Clock,
  current: Check,
}

const level = (state: CareState) => attention({ state })

export function CareStatus({ state }: { state: CareState }) {
  const { t } = useTranslation()
  const Icon = statusIcon[state as keyof typeof statusIcon]
  return (
    <span
      className={`inline-flex w-fit items-center gap-1 rounded-full px-2 py-0.5 text-xs font-medium ${careTone[level(state)].chip}`}
    >
      {Icon && <Icon className="size-3 shrink-0" aria-hidden="true" />}
      {t(`workshop.care.states.${state}`)}
    </span>
  )
}

const progressKey = { exact: 'progress', estimate: 'estimateProgress', minimum: 'minimumProgress' } as const

/** `resting` shows what was used without a warning, for what is no longer in service. */
export function Condition({ value, resting }: { value: ConditionStatus; resting?: boolean }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const amount = (amount: number) => formatUsageMetric(value.metric, amount, units)
  const used = Math.max(0, Math.min(value.limit, value.minimum))
  const label = t(`workshop.care.metrics.${value.metric}`)
  const tone = careTone[resting ? 'clarify' : level(value.reported ? 'dueSoon' : value.state)]
  return (
    <li className="space-y-1">
      <div className="flex flex-wrap justify-between gap-x-3 gap-y-0.5 text-sm">
        <span>
          {label}
          <span className="text-neutral-600 dark:text-neutral-400">
            {' · '}
            {t(`workshop.care.status.${progressKey[value.certainty]}`, {
              value: amount(value.certainty === 'minimum' ? value.minimum : value.value),
              limit: amount(value.limit),
            })}
          </span>
        </span>
        <span className={`font-semibold ${tone.text}`}>
          {value.reported
            ? t(`workshop.care.reported.${value.reported.state}`)
            : value.state === 'unclear' || value.state === 'due'
              ? t(`workshop.care.states.${value.state}`)
              : remainingText(value, units, t)}
        </span>
      </div>
      <div
        role="meter"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={value.limit}
        aria-valuenow={used}
        className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700"
      >
        <div
          className={`h-full rounded-full ${tone.bar}`}
          style={{ width: `${value.limit > 0 ? (used / value.limit) * 100 : 0}%` }}
        />
      </div>
      {value.reported && (
        <p className={mutedClass}>{t('workshop.care.reported.help', { value: amount(value.reported.value) })}</p>
      )}
      {/* The task itself asks for an unknown start, so a gap in the history is not repeated here. */}
      <CertaintyNotes
        reading={{ ...value, historyGap: false }}
        minimum={amount(value.minimum)}
        className={mutedClass}
      />
    </li>
  )
}

export function TaskConditions({ status, resting }: { status: TaskStatus; resting?: boolean }) {
  const { t } = useTranslation()
  const conditions = status.conditions ?? []
  const primary = conditions[status.primary]
  const others = conditions.filter((_, index) => index !== status.primary)
  if (!conditions.length) return null
  return (
    <>
      {primary && (
        <ul>
          <Condition value={primary} resting={resting} />
        </ul>
      )}
      {others.length > 0 && (
        <details className="text-sm">
          <summary className="cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
            {t('workshop.care.status.otherConditions', { count: others.length })}
          </summary>
          <ul className="mt-1 space-y-3">
            {others.map(value => (
              <Condition key={value.metric} value={value} resting={resting} />
            ))}
          </ul>
        </details>
      )}
    </>
  )
}

/**
 * Why a usage forecast has no date: the target rests, too few days or uses
 * were recorded yet, it was not used lately, or the basis is unreliable.
 */
function missingForecast(forecast: TaskForecast) {
  if (!forecast.active) return 'workshop.care.status.inactiveForecast'
  if (forecastInsufficient(forecast)) return 'workshop.care.status.insufficientForecast'
  if (!forecast.conditions?.some(condition => condition.dailyRate > 0)) return 'workshop.care.status.unusedForecast'
  return 'workshop.care.status.noForecast'
}

export function Forecast({ forecast, zone }: { forecast: TaskForecast; zone: string }) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const date = (at: string) => partDate(at, zone, i18n.language)
  return (
    <details className="text-sm">
      <summary className="cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
        {forecast.dueAt
          ? (forecastRangeText(forecast, zone, i18n.language, t) ??
            t('workshop.care.status.deadline', { date: date(forecast.dueAt) }))
          : t(missingForecast(forecast))}
      </summary>
      <div className={`mt-1 ${mutedClass}`}>
        <p>
          {t('workshop.care.status.forecastBasis', {
            days: forecast.eligibleDays,
            uses: forecast.uses,
            asOf: date(forecast.asOf),
          })}
        </p>
        {!forecast.active && forecast.dueAt && <p>{t('workshop.care.status.inactiveForecast')}</p>}
        {(forecast.missingDays > 0 || forecast.missingUses > 0) && (
          <p>{t('workshop.care.status.forecastMissing', { days: forecast.missingDays, uses: forecast.missingUses })}</p>
        )}
        {forecast.conditions
          ?.filter(condition => condition.dailyRate > 0)
          .map(condition => (
            <p key={condition.metric}>
              {t('workshop.care.status.rate', {
                value: formatUsageMetric(condition.metric, condition.dailyRate, units),
              })}
            </p>
          ))}
      </div>
    </details>
  )
}

export interface ListActions {
  zone: string
  edit: (editor: CareEditor) => void
  onTargetSelect?: (target: CareRow['target']) => void
}

/** Where a task came from when nobody entered it by hand. */
export function taskOrigin({ id, key }: { id: string; key?: string }, t: TFunction) {
  if (parseLegacyId(id)) return t('workshop.care.origin.earlier')
  return key ? t('workshop.care.origin.default') : undefined
}

/** A part with what tells it from others of its name: its place and its equipment. */
export function TargetContext({
  row,
  onTargetSelect,
  context,
}: Pick<ListActions, 'onTargetSelect'> & { row: CareRow; context: readonly (string | undefined)[] }) {
  const shown = context.filter(Boolean).join(' · ')
  return (
    <div className="flex flex-wrap items-baseline gap-x-2">
      <TargetName row={row} onTargetSelect={onTargetSelect} />
      {shown && <span className={`${mutedClass} [overflow-wrap:anywhere]`}>{shown}</span>}
    </div>
  )
}

export function TargetName({ row, onTargetSelect }: Pick<ListActions, 'onTargetSelect'> & { row: CareRow }) {
  const name = nameOf(row)
  return onTargetSelect ? (
    <button
      className={`${linkClass} text-start [overflow-wrap:anywhere]`}
      type="button"
      onClick={() => onTargetSelect(row.target)}
    >
      {name}
    </button>
  ) : (
    <p className={`${mutedClass} [overflow-wrap:anywhere]`}>{name}</p>
  )
}

function Trend({ points }: { points: readonly MeasurementPoint[] }) {
  const { t } = useTranslation()
  const ref = useRef<HTMLCanvasElement>(null)
  useEffect(() => {
    const canvas = ref.current
    const paint = canvas?.getContext('2d')
    if (!canvas || !paint || points.length < 2) return
    const start = Date.parse(points[0].at)
    const duration = Date.parse(points[points.length - 1].at) - start
    const values = points.map(point => point.value)
    const min = Math.min(...values)
    const span = Math.max(...values) - min
    paint.clearRect(0, 0, canvas.width, canvas.height)
    paint.strokeStyle = getComputedStyle(canvas).color
    paint.lineWidth = 3
    paint.beginPath()
    points.forEach((point, index) => {
      const x =
        3 + (canvas.width - 6) * (duration ? (Date.parse(point.at) - start) / duration : index / (points.length - 1))
      const y = span ? 3 + (canvas.height - 6) * (1 - (point.value - min) / span) : canvas.height / 2
      if (index === 0) paint.moveTo(x, y)
      else paint.lineTo(x, y)
    })
    paint.stroke()
  }, [points])
  return points.length > 1 ? (
    <canvas
      ref={ref}
      width={176}
      height={54}
      className="h-7 w-24 text-accent-DEFAULT"
      role="img"
      aria-label={t('workshop.care.status.trend')}
    />
  ) : null
}

export function MeasurementList({
  rows,
  points,
  ...props
}: ListActions & {
  rows: readonly CareRow[]
  points: readonly ServicePoint[]
}) {
  const { t, i18n } = useTranslation()
  const place = usePlaceLabel(rows)
  const format = (value: number) => fmtNumber(value, { maximumSignificantDigits: 9 }, i18n.language)
  const entries = rows
    .flatMap(row => {
      const statuses = new Map(row.care?.measurements?.map(status => [status.id, status]))
      return (row.care?.series ?? []).map(series => ({ row, series, status: statuses.get(series.id) }))
    })
    .sort((a, b) => Number(!!b.status?.warning) - Number(!!a.status?.warning))
  const bySeries = new Map<string, ServicePoint[]>()
  for (const point of points) {
    const entries = bySeries.get(point.seriesId) ?? []
    entries.push(point)
    bySeries.set(point.seriesId, entries)
  }
  if (!entries.length) return <p className={mutedClass}>{t('workshop.care.empty.measurements')}</p>
  return (
    <ul
      className={`divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800 ${listGrid}`}
    >
      {entries.map(({ row, series, status }) => {
        const history = (bySeries.get(series.id) ?? []).sort(
          (a, b) => compareChangeInstants(a.at, b.at) || a.order - b.order,
        )
        const latest = status ? status.latest : history[history.length - 1]
        const editSeries = () => props.edit({ kind: 'series', target: row.target, series })
        return (
          <li key={series.id} data-care-id={series.id} tabIndex={-1} className={rowClass}>
            <div className="min-w-0 space-y-1">
              <TargetContext
                row={row}
                onTargetSelect={props.onTargetSelect}
                context={[place(row.today?.position, row.name)]}
              />
              <p className="font-semibold [overflow-wrap:anywhere]">{series.name}</p>
              {status?.warning && <CareStatus state="wearLimit" />}
            </div>
            <div className="flex min-w-0 flex-wrap items-center gap-3">
              <div>
                {latest ? (
                  <>
                    <p className="font-medium">{measurementText(latest.value, series.unit, format, t)}</p>
                    <time className={mutedClass} dateTime={latest.at}>
                      {formatChangeInstant(latest.at, i18n.language, props.zone)}
                    </time>
                  </>
                ) : (
                  <p className={mutedClass}>{t('workshop.care.empty.readings')}</p>
                )}
                {series.limit !== undefined ? (
                  <p className={mutedClass}>{measurementLimit(series, format, t)}</p>
                ) : (
                  <p className={mutedClass}>
                    {t('workshop.care.status.noLimit')}{' '}
                    <button type="button" className={linkClass} onClick={editSeries}>
                      {t('workshop.care.actions.setLimit')}
                    </button>
                  </p>
                )}
              </div>
              <Trend points={history} />
            </div>
            <div className={rowActionsClass}>
              <button
                type="button"
                className={`h-9 ${secondaryClass}`}
                onClick={() => props.edit({ kind: 'point', target: row.target, seriesId: series.id })}
              >
                <Ruler className="size-4" aria-hidden="true" />
                {t('workshop.care.actions.addReading')}
              </button>
              <RowActions
                onEdit={editSeries}
                onDelete={() => props.edit({ kind: 'deleteSeries', target: row.target, series })}
              />
            </div>
            {!!history.length && (
              <details className="text-sm md:col-span-full">
                <summary className="cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
                  {t('workshop.care.status.readings', { count: history.length })}
                </summary>
                <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
                  {[...history].reverse().map(point => (
                    <li key={point.id} className="flex flex-wrap items-center gap-2 py-2">
                      <time dateTime={point.at}>{formatChangeInstant(point.at, i18n.language, props.zone)}</time>
                      <strong>{measurementText(point.value, series.unit, format, t)}</strong>
                      <button
                        type="button"
                        className={linkClass}
                        onClick={() => props.edit({ kind: 'point', target: row.target, point })}
                      >
                        {t('gearPages.actions.edit')}
                      </button>
                      <button
                        type="button"
                        className={linkClass}
                        onClick={() => props.edit({ kind: 'deletePoint', target: row.target, point })}
                      >
                        {t('gearPages.actions.delete')}
                      </button>
                    </li>
                  ))}
                </ul>
              </details>
            )}
          </li>
        )
      })}
    </ul>
  )
}

interface WorkLogProps extends ListActions {
  rows: readonly CareRow[]
  /** Whether entries of assembly work can be changed here as well. */
  correctsWork: boolean
}

export function WorkLog({ events, ...props }: WorkLogProps & { events: readonly ServiceEvent[] }) {
  const { t } = useTranslation()
  const gears = gearNames(props.rows)
  const sorted = [...events].sort((a, b) => compareChangeInstants(b.at, a.at) || b.order - a.order)
  if (!sorted.length) return <p className={mutedClass}>{t('workshop.care.empty.log')}</p>
  return (
    <ul className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
      {sorted.map(event => (
        <LogEntry key={event.id} {...props} event={event} gears={gears} />
      ))}
    </ul>
  )
}

function LogEntry({
  event,
  rows,
  gears,
  correctsWork,
  ...props
}: WorkLogProps & { event: ServiceEvent; gears: ReadonlyMap<string, string> }) {
  const { t, i18n } = useTranslation()
  const { row } = useCareRow(event.target, rows)
  const { title, tasks } = workTitle(event, row, t)
  const gear = row && row.target.kind !== 'gear' ? gears.get(row.today?.gearId ?? '') : undefined
  return (
    <li
      data-care-id={event.id}
      tabIndex={-1}
      className="flex flex-wrap items-start justify-between gap-2 rounded-sm py-3 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
    >
      <div className="min-w-0 space-y-1 [overflow-wrap:anywhere]">
        <time className={mutedClass} dateTime={event.at}>
          {formatChangeInstant(event.at, i18n.language, props.zone)}
        </time>
        <p className="font-medium">{title}</p>
        {row && <TargetContext row={row} onTargetSelect={props.onTargetSelect} context={[gear]} />}
        {tasks && <p className={mutedClass}>{tasks}</p>}
        {event.notes && <p className="whitespace-pre-wrap text-sm">{event.notes}</p>}
      </div>
      {(deletableEvent(event) || (correctsWork && !!event.operationId)) && (
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            className={secondaryClass}
            onClick={() => props.edit({ kind: 'event', target: event.target, event })}
          >
            {t('gearPages.actions.edit')}
          </button>
          <button
            type="button"
            className={linkClass}
            onClick={() => props.edit({ kind: 'deleteEvent', target: event.target, event })}
          >
            {t('gearPages.actions.delete')}
          </button>
        </div>
      )}
    </li>
  )
}
