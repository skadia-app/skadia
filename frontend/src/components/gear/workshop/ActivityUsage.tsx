import type { CSSProperties, ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopEvidence, WorkshopMetric } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatUsageMetric, readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'

export interface ActivityUsageRow {
  key: string
  evidence: WorkshopEvidence
  /** The activity, usually as a link. */
  title: ReactNode
  /** When it took place, and further facts on the same line. */
  subtitle: ReactNode
  /** Hints and details below the values. */
  notes?: ReactNode
  actions?: ReactNode
}

const sourceLabels: Readonly<Record<string, string>> = {
  recorded: 'workshop.parts.source.recorded',
  lift_adjusted: 'workshop.parts.source.liftAdjusted',
  override: 'workshop.parts.source.override',
  conflicting_overrides: 'workshop.parts.source.conflicting',
  assigned_legs: 'workshop.parts.source.assignedLegs',
  '': 'workshop.parts.source.missing',
}

/** Sources that say why a value is absent; the reading then carries none to show. */
const withoutValue = new Set(['', 'assigned_legs', 'conflicting_overrides'])

/**
 * Activities with what each added to the usage: one line per activity with aligned columns where there is
 * room, labelled values below the title in a narrow box. A value names its source only when it is not the
 * recorded one, and a metric without any reading gets no column.
 */
export function ActivityUsage({ rows, metric }: { rows: readonly ActivityUsageRow[]; metric?: WorkshopMetric }) {
  const { t } = useTranslation()
  // Every row is one activity, so a count would only repeat that.
  const metrics = metric
    ? [metric]
    : readingMetrics.filter(
        key => key !== 'activity_count' && rows.some(({ evidence }) => evidence.readings?.[key]?.source),
      )
  const actions = rows.some(row => row.actions)
  const columns = `minmax(0,1fr) repeat(${metrics.length}, 5.5rem)${actions ? ' 4rem' : ''}`
  const line = 'gap-x-3 @2xl:grid @2xl:grid-cols-(--columns)'
  return (
    <div className="@container" style={{ '--columns': columns } as CSSProperties}>
      {metrics.length > 0 && (
        <div
          className={`hidden items-end border-b border-neutral-200 pb-1.5 text-xs text-neutral-600 dark:border-neutral-800 dark:text-neutral-400 ${line}`}
          aria-hidden="true"
        >
          <span />
          {metrics.map(key => (
            <span key={key} className="text-end">
              {t(usageMetricLabels[key])}
            </span>
          ))}
        </div>
      )}
      <ol className="divide-y divide-neutral-200 border-b border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
        {rows.map(row => (
          <li key={row.key} className="py-2 text-sm">
            <div className={`relative space-y-1 @2xl:space-y-0 ${line}`}>
              <div className={`min-w-0 ${row.actions ? '@max-2xl:pe-16' : ''}`}>
                <div className="wrap-anywhere">{row.title}</div>
                <div className="flex flex-wrap gap-x-2 text-xs text-neutral-600 dark:text-neutral-400">
                  {row.subtitle}
                </div>
              </div>
              <dl className="flex flex-wrap gap-x-4 gap-y-0.5 text-xs tabular-nums @2xl:contents @2xl:text-sm">
                {metrics.map(key => (
                  <Reading key={key} metric={key} evidence={row.evidence} />
                ))}
              </dl>
              {row.actions && (
                <div className="absolute end-0 top-0 flex justify-end gap-0.5 @2xl:static">{row.actions}</div>
              )}
            </div>
            {row.notes && (
              <div className="mt-1 space-y-1 text-xs text-neutral-600 empty:hidden dark:text-neutral-400">
                {row.notes}
              </div>
            )}
          </li>
        ))}
      </ol>
    </div>
  )
}

function Reading({ metric, evidence }: { metric: WorkshopMetric; evidence: WorkshopEvidence }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const reading = evidence.readings?.[metric]
  const source = reading?.source ?? ''
  const label = sourceLabels[source]
  const hints = [
    source && source !== 'recorded' && (label ? t(label) : source),
    evidence.coveredByOpening?.includes(metric) && t('workshop.parts.coveredByOpening'),
  ].filter(Boolean)
  return (
    <div className="flex flex-wrap items-baseline gap-x-1 @2xl:block @2xl:text-end">
      <dt className="text-neutral-600 @2xl:sr-only dark:text-neutral-400">{t(usageMetricLabels[metric])}</dt>
      <dd className="font-medium" title={source ? undefined : t('workshop.parts.source.missing')}>
        {formatUsageMetric(metric, withoutValue.has(source) ? undefined : reading?.value, units)}
      </dd>
      {hints.length > 0 && <dd className="text-xs text-neutral-600 dark:text-neutral-400">{hints.join(' · ')}</dd>}
    </div>
  )
}
