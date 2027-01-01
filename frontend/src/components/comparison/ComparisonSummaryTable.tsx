// ComparisonSummaryTable — N-column summary statistics per visible source.
// Best-value per row is highlighted (bold).
// When a timeRange is set in the comparison store, stats are computed for
// that range only using the source's stream data.

import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { useSources } from './SourcesContext'
import { useComparisonStore } from './useComparisonStore'
import type { Activity, StreamPoint } from '@/api/types'
import { formatDuration } from '@/lib/utils'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatSpeedValue } from '@/lib/sportFieldLabels'
import { fmtHr, fmtPower } from '@/lib/format'
import { normalizedPower } from '@/lib/trainingValues'

function nanFallback(v: number): number | null {
  return isNaN(v) ? null : v
}

// Average of values (ignores NaN)
function avg(vals: number[]): number | null {
  const valid = vals.filter(v => !isNaN(v) && isFinite(v))
  if (valid.length === 0) return null
  return valid.reduce((a, b) => a + b, 0) / valid.length
}

// Maximum of values (ignores NaN)
function max(vals: number[]): number | null {
  const valid = vals.filter(v => !isNaN(v) && isFinite(v))
  if (valid.length === 0) return null
  return Math.max(...valid)
}

// ── Stream-range statistics ───────────────────────────────────────────────────

interface RangeStats {
  avgSpeedMs: number | null
  avgHr: number | null
  maxHr: number | null
  avgPower: number | null
  avgCadence: number | null
}

function computeRangeStats(streams: StreamPoint[] | undefined, timeRange: [number, number] | null): RangeStats {
  if (!streams || streams.length === 0) {
    return { avgSpeedMs: null, avgHr: null, maxHr: null, avgPower: null, avgCadence: null }
  }

  const t0 = new Date(streams[0].time).getTime()
  const filtered = timeRange
    ? streams.filter(s => {
        const elapsed = (new Date(s.time).getTime() - t0) / 1000
        return elapsed >= timeRange[0] && elapsed <= timeRange[1]
      })
    : streams

  return {
    avgSpeedMs: nanFallback(avg(filtered.map(s => s.speed_ms ?? NaN)) ?? NaN),
    avgHr: nanFallback(avg(filtered.map(s => s.heart_rate ?? NaN)) ?? NaN),
    maxHr: nanFallback(max(filtered.map(s => s.heart_rate ?? NaN)) ?? NaN),
    avgPower: nanFallback(avg(filtered.map(s => s.power_w ?? NaN)) ?? NaN),
    // Without zeros, like the stored averages: coasting is no cadence.
    avgCadence: nanFallback(avg(filtered.map(s => s.cadence || NaN)) ?? NaN),
  }
}

// ── Metric row definitions ────────────────────────────────────────────────────

interface MetricValue {
  display: string
  raw: number | null
  /** The value is the previous one until the new one that is due is there. */
  pending?: boolean
}

interface SourceMetrics {
  distance: MetricValue
  duration: MetricValue
  elevationGain: MetricValue
  avgSpeed: MetricValue
  avgHr: MetricValue
  maxHr: MetricValue
  avgPower: MetricValue
  np: MetricValue
  avgCadence: MetricValue
}

const METRIC_LABELS: Array<{ key: keyof SourceMetrics; labelKey: string; higherIsBetter?: boolean }> = [
  { key: 'distance', labelKey: 'distance', higherIsBetter: true },
  { key: 'duration', labelKey: 'duration', higherIsBetter: false },
  { key: 'elevationGain', labelKey: 'elevationGain', higherIsBetter: true },
  { key: 'avgSpeed', labelKey: 'avgSpeed', higherIsBetter: true },
  { key: 'avgHr', labelKey: 'avgHeartRate', higherIsBetter: false },
  { key: 'maxHr', labelKey: 'maxHeartRate', higherIsBetter: false },
  { key: 'avgPower', labelKey: 'avgPower', higherIsBetter: true },
  { key: 'np', labelKey: 'np', higherIsBetter: true },
  { key: 'avgCadence', labelKey: 'avgCadence', higherIsBetter: false },
]

function buildSourceMetrics(
  src: { activity?: Activity; streams?: StreamPoint[] },
  timeRange: [number, number] | null,
  sportType: string,
  unitFormatters: Pick<UnitFormatters, 'formatDistance' | 'formatElevation' | 'options'>,
): SourceMetrics {
  const a = src.activity
  const rangeStats = computeRangeStats(src.streams, timeRange)
  const usingRange = timeRange !== null
  const np = a ? normalizedPower(a) : null

  // Speed display
  const effectiveSpeedMs = usingRange ? (rangeStats.avgSpeedMs ?? a?.avg_speed_ms) : a?.avg_speed_ms
  const speedDisplay =
    effectiveSpeedMs != null && effectiveSpeedMs > 0
      ? formatSpeedValue(effectiveSpeedMs, sportType, undefined, unitFormatters.options)
      : '\u2014'

  return {
    distance: {
      display: a?.distance_m != null ? unitFormatters.formatDistance(a.distance_m) : '\u2014',
      raw: a?.distance_m ?? null,
    },
    duration: {
      display: a?.elapsed_time_s != null ? formatDuration(a.elapsed_time_s) : '\u2014',
      raw: a?.elapsed_time_s ?? null,
    },
    elevationGain: {
      display: unitFormatters.formatElevation(a?.elevation_gain_m),
      raw: a?.elevation_gain_m ?? null,
    },
    avgSpeed: {
      display: speedDisplay,
      raw: effectiveSpeedMs ?? null,
    },
    avgHr: {
      display: fmtHr(usingRange ? rangeStats.avgHr : a?.avg_heart_rate),
      raw: usingRange ? rangeStats.avgHr : (a?.avg_heart_rate ?? null),
    },
    maxHr: {
      display: fmtHr(usingRange ? rangeStats.maxHr : a?.max_heart_rate),
      raw: usingRange ? rangeStats.maxHr : (a?.max_heart_rate ?? null),
    },
    avgPower: {
      display: fmtPower(usingRange ? rangeStats.avgPower : a?.avg_power_w),
      raw: usingRange ? rangeStats.avgPower : (a?.avg_power_w ?? null),
    },
    np: {
      display: fmtPower(np),
      raw: np,
      pending: np != null && a?.load_recompute_pending,
    },
    avgCadence: {
      display:
        usingRange && rangeStats.avgCadence != null
          ? `${Math.round(rangeStats.avgCadence)} rpm`
          : a?.avg_cadence != null
            ? `${Math.round(a.avg_cadence)} rpm`
            : '\u2014',
      raw: usingRange ? rangeStats.avgCadence : (a?.avg_cadence ?? null),
    },
  }
}

function findBestIdx(metrics: SourceMetrics[], key: keyof SourceMetrics, higherIsBetter?: boolean): number | null {
  const values = metrics.map(m => m[key].raw)
  const validIdxs = values.map((v, i) => ({ v, i })).filter(({ v }) => v != null && !isNaN(v as number))
  if (validIdxs.length < 2) return null
  const hib = higherIsBetter ?? false
  return validIdxs.reduce((best, curr) =>
    hib
      ? (curr.v as number) > (best.v as number)
        ? curr
        : best
      : (curr.v as number) < (best.v as number)
        ? curr
        : best,
  ).i
}

// ── Component ─────────────────────────────────────────────────────────────────

interface ComparisonSummaryTableProps {
  /** Label for the first column header. */
  metricColumnLabel?: string
}

export default function ComparisonSummaryTable({ metricColumnLabel }: ComparisonSummaryTableProps) {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()
  const { visibleSources } = useSources()
  const timeRange = useComparisonStore(s => s.timeRange)

  const primarySportType = visibleSources[0]?.activity?.sport_type ?? 'generic'

  const metrics = useMemo<SourceMetrics[]>(
    () => visibleSources.map(src => buildSourceMetrics(src, timeRange, primarySportType, unitFormatters)),
    [visibleSources, timeRange, primarySportType, unitFormatters],
  )

  if (visibleSources.length === 0) return null

  // The metric names stay in place while the sources scroll sideways. They need
  // an opaque background that matches the page or the tint of the header row.
  const labelCell = 'sticky left-0 z-10'
  // On phones both widths are set, so that 30px of the next recording always show:
  // label column 7.5rem, cell padding 1rem, rest of the next column 1.875rem.
  const labelWidth = 'w-26 sm:w-auto'
  const sourceWidth = 'w-[clamp(5rem,calc(100cqw-10.375rem),9rem)] sm:w-auto'

  return (
    // The frame shows the focus: the sticky cells would paint over a ring inside it.
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden has-focus-visible:outline-2 has-focus-visible:outline-accent-DEFAULT">
      {timeRange && (
        <div className="px-4 py-2 text-xs text-neutral-400 dark:text-neutral-500 bg-neutral-50 dark:bg-neutral-900/50 border-b border-neutral-200 dark:border-neutral-800">
          {t('comparisonCharts.selectedRangeStats')}
        </div>
      )}
      <div
        role="region"
        aria-label={t('comparisonCharts.summaryTable')}
        // For the keyboard, which scrolls what has the focus.
        tabIndex={0}
        className="@container overflow-x-auto focus-visible:outline-none"
      >
        <table className="w-full text-xs sm:text-sm">
          <thead>
            <tr className="border-b border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/50">
              <th
                scope="col"
                className={`${labelCell} bg-neutral-50 dark:bg-neutral-950 dark:bg-linear-to-r dark:from-neutral-900/50 dark:to-neutral-900/50 text-left px-2 sm:px-4 py-3 font-medium text-neutral-500 dark:text-neutral-400 sm:w-36`}
              >
                <div className={labelWidth}>{metricColumnLabel ?? t('comparisonCharts.metric')}</div>
              </th>
              {visibleSources.map(src => (
                <th key={src.id} scope="col" className="text-left px-2 sm:px-4 py-3">
                  <div className={`${sourceWidth} flex items-center gap-1.5 sm:gap-2`}>
                    <div className="w-2.5 h-2.5 rounded-full flex-shrink-0" style={{ backgroundColor: src.color }} />
                    <span className="min-w-0 sm:w-max wrap-anywhere font-medium text-neutral-800 dark:text-neutral-200">
                      {src.label}
                    </span>
                  </div>
                </th>
              ))}
            </tr>
          </thead>
          <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
            {METRIC_LABELS.map(({ key, labelKey, higherIsBetter }) => {
              const bestIdx = findBestIdx(metrics, key, higherIsBetter)
              return (
                <tr key={key}>
                  <th
                    scope="row"
                    className={`${labelCell} bg-white dark:bg-neutral-950 px-2 sm:px-4 py-2.5 text-left text-neutral-500 dark:text-neutral-400 font-medium`}
                  >
                    {t(`comparisonCharts.summaryMetrics.${labelKey}`)}
                  </th>
                  {metrics.map((m, i) => (
                    <td
                      key={visibleSources[i]?.id ?? i}
                      className={`px-2 sm:px-4 py-2.5 tabular-nums ${
                        bestIdx === i
                          ? 'text-neutral-900 dark:text-neutral-100 font-semibold'
                          : 'text-neutral-600 dark:text-neutral-400'
                      }`}
                    >
                      {m[key].display}
                      {m[key].pending && (
                        <p className="text-xs font-normal text-neutral-600 dark:text-neutral-300">
                          {t('activityStats.recomputePending')}
                        </p>
                      )}
                    </td>
                  ))}
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </div>
  )
}
