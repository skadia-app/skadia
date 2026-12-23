import { CircleAlert, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { compareChangeInstants } from './changeTimeValue'
import { CareStatus } from './maintenance/CareLists'
import { measurementLimit, measurementText, measurementNumber } from './maintenance/conditionText'
import type { CareEditor } from './maintenance/types'
import type { ServicePoint, ServiceSeries, WorkshopRow } from '@/api/workshop'
import { secondaryClass, inlineLinkClass } from './controls'
import { partDate } from './dates'
import { useRecords } from './useRecords'
import { ReadState } from './readState'

export interface PartMeasurementsProps {
  row: WorkshopRow
  zone: string
  /** Opens a care editor; without it the readings are shown read-only. */
  onEdit?: (editor: CareEditor) => void
}

/** Measurement series of one part: a small chart with the wear limit and every reading. */
export function PartMeasurements({ row, zone, onEdit }: PartMeasurementsProps) {
  const { t } = useTranslation()
  const series = row.care?.series ?? []
  const points = useRecords({ view: 'part', part: row.target.id, section: 'points' }, series.length > 0)
  const target = row.target
  return (
    <section className="space-y-3" aria-labelledby={`measurements-${target.id}`}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id={`measurements-${target.id}`} className="font-semibold">
          {t('workshop.parts.measurements.title')}
        </h3>
        {onEdit && (
          <button
            type="button"
            className={`inline-flex items-center gap-1 text-sm ${inlineLinkClass}`}
            onClick={() => onEdit({ kind: 'series', target })}
          >
            <Plus className="size-4" aria-hidden="true" />
            {t('workshop.parts.measurements.addSeries')}
          </button>
        )}
      </div>
      {!series.length && (
        <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.parts.measurements.empty')}</p>
      )}
      {!!series.length && (
        <ReadState pending={points.pending && !points.view} failed={points.failed} onRetry={points.retry} />
      )}
      {series.map(item => (
        <Series
          key={item.id}
          series={item}
          points={(points.view?.points ?? []).filter(point => point.seriesId === item.id)}
          warning={!!row.care?.measurements?.find(status => status.id === item.id)?.warning}
          zone={zone}
          onEdit={onEdit && (editor => onEdit({ ...editor, target }))}
        />
      ))}
      {points.more && (
        <button type="button" className={secondaryClass} onClick={points.load}>
          {t('workshop.parts.loadMore')}
        </button>
      )}
    </section>
  )
}

/** Whether a reading has reached the wear limit of its series. */
export function beyondLimit(series: Pick<ServiceSeries, 'limit' | 'direction'>, value: number) {
  if (series.limit === undefined) return false
  return series.direction === 'increasing' ? value >= series.limit : value <= series.limit
}

function Series({
  series,
  points,
  warning,
  zone,
  onEdit,
}: {
  series: ServiceSeries
  points: readonly ServicePoint[]
  /** The series' current state is past its wear limit, as on the maintenance plan. */
  warning: boolean
  zone: string
  onEdit?: (editor: CareEditor) => void
}) {
  const { t, i18n } = useTranslation()
  const number = measurementNumber(i18n.language)
  const value = (n: number) => measurementText(n, series.unit, number, t)
  const ordered = [...points].sort((a, b) => compareChangeInstants(a.at, b.at) || a.order - b.order)
  return (
    <div className="space-y-2 border-t border-neutral-200 pt-3 dark:border-neutral-800">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div className="space-y-1">
          <p className="font-medium wrap-anywhere">{series.name}</p>
          {warning && <CareStatus state="wearLimit" />}
        </div>
        {series.limit !== undefined && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">{measurementLimit(series, number, t)}</p>
        )}
      </div>
      <Chart points={ordered} series={series} label={series.name} />
      {ordered.length ? (
        <ol className="divide-y divide-neutral-200 text-sm tabular-nums dark:divide-neutral-800">
          {[...ordered].reverse().map(point => (
            <li key={point.id} className="flex items-baseline justify-between gap-2 py-1.5">
              {onEdit ? (
                <button
                  type="button"
                  className={inlineLinkClass}
                  aria-label={t('workshop.parts.measurements.editReading', {
                    date: partDate(point.at, zone, i18n.language),
                  })}
                  onClick={() => onEdit({ kind: 'point', point })}
                >
                  {partDate(point.at, zone, i18n.language)}
                </button>
              ) : (
                <time dateTime={point.at}>{partDate(point.at, zone, i18n.language)}</time>
              )}
              {beyondLimit(series, point.value) ? (
                <span className="inline-flex items-center gap-1 font-semibold text-rose-700 dark:text-rose-300">
                  <CircleAlert className="size-3.5 shrink-0" aria-hidden="true" />
                  {t('workshop.parts.measurements.beyondLimit', { value: value(point.value) })}
                </span>
              ) : (
                <span className="font-semibold">{value(point.value)}</span>
              )}
            </li>
          ))}
        </ol>
      ) : (
        <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.care.empty.readings')}</p>
      )}
      {onEdit && (
        <button
          type="button"
          className={`${secondaryClass} w-full`}
          onClick={() => onEdit({ kind: 'point', seriesId: series.id })}
        >
          <Plus className="size-4" aria-hidden="true" />
          {t('workshop.care.actions.addReading')}
        </button>
      )}
    </div>
  )
}

const width = 300
const height = 72
const pad = 6

/** Line of the readings over time with the wear limit as a dashed line; one reading is a dot. */
function Chart({ points, series, label }: { points: readonly ServicePoint[]; series: ServiceSeries; label: string }) {
  const { t } = useTranslation()
  const limit = series.limit
  if (!points.length) return null
  const times = points.map(point => Date.parse(point.at))
  const values = points.map(point => point.value)
  const all = limit === undefined ? values : [...values, limit]
  const min = Math.min(...all)
  const span = Math.max(...all) - min || 1
  const start = times[0]
  const duration = times[times.length - 1] - start
  const x = (index: number) =>
    points.length === 1
      ? width / 2
      : pad + (width - 2 * pad) * (duration ? (times[index] - start) / duration : index / (points.length - 1))
  const y = (n: number) => pad + (height - 2 * pad) * (1 - (n - min) / span)
  const line = points.map((point, index) => `${x(index).toFixed(1)},${y(point.value).toFixed(1)}`).join(' ')
  return (
    <svg
      viewBox={`0 0 ${width} ${height}`}
      className="h-18 w-full text-accent-DEFAULT"
      role="img"
      aria-label={t('workshop.parts.measurements.chart', { name: label })}
      preserveAspectRatio="none"
    >
      {limit !== undefined && (
        <line
          x1={pad}
          x2={width - pad}
          y1={y(limit)}
          y2={y(limit)}
          className="stroke-rose-600 dark:stroke-rose-400"
          strokeWidth={1}
          strokeDasharray="4 3"
          vectorEffect="non-scaling-stroke"
        />
      )}
      {points.length > 1 && (
        <polyline
          points={line}
          fill="none"
          stroke="currentColor"
          strokeWidth={2}
          strokeLinejoin="round"
          vectorEffect="non-scaling-stroke"
        />
      )}
      {points.map((point, index) => (
        <circle
          key={point.id}
          cx={x(index)}
          cy={y(point.value)}
          r={2.5}
          className={beyondLimit(series, point.value) ? 'fill-rose-600 dark:fill-rose-400' : 'fill-current'}
        />
      ))}
    </svg>
  )
}
