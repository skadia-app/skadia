import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { useWorkshopPages, type WorkshopEvidence, type WorkshopMetric, type WorkshopFilters } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { ActivityUsage } from './ActivityUsage'
import { formatWorkshopTotal } from './format'
import { formatUsageMetric, readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { partActivityHref } from './partPresentation'
import { inlineLinkClass } from './controls'
import { partDate } from './dates'
import { LoadMore, ReadState } from './readState'

export function PartEvidence({
  query,
  equipmentNames,
  metric,
}: {
  query: WorkshopFilters
  equipmentNames?: ReadonlyMap<string, string>
  metric?: WorkshopMetric
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const evidence = useWorkshopPages({ ...query, section: 'evidence', order: 'desc' })
  const rows = evidence.data?.pages.flatMap(page => page.evidence) ?? []
  const first = evidence.data?.pages[0]

  if (!first) return <ReadState pending failed={evidence.isError} onRetry={evidence.refetch} />
  if (!rows.length)
    return <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshop.parts.noEvidence')}</p>

  const at = (row: WorkshopEvidence) => (
    <time dateTime={row.startedAt}>{partDate(row.startedAt, first?.zone ?? 'UTC', units.options.locale, true)}</time>
  )
  return (
    <div className="space-y-2">
      <p className="text-sm text-neutral-600 dark:text-neutral-400">
        {t('workshop.parts.evidenceCount', { count: first?.counts.evidence })}
      </p>
      {!!first?.intervalTotals && (
        <p className="flex flex-wrap gap-x-4 gap-y-1 text-sm tabular-nums">
          {readingMetrics
            .filter(key => key !== 'activity_count' && first.intervalTotals?.[key])
            .map(key => (
              <span key={key}>
                <span className="text-neutral-600 dark:text-neutral-400">{t(usageMetricLabels[key])}</span>{' '}
                <span className="font-medium">{formatWorkshopTotal(key, first.intervalTotals ?? {}, units)}</span>
              </span>
            ))}
        </p>
      )}
      <ActivityUsage
        metric={metric}
        rows={rows.map(row => {
          const equipmentName = equipmentNames?.get(row.gearId)
          return {
            key: `${row.gearId}/${row.activityId}/${row.position ?? ''}`,
            evidence: row,
            title: (
              <Link className={inlineLinkClass} to={partActivityHref(row.activityId)}>
                {row.activityTitle || at(row)}
              </Link>
            ),
            subtitle: (
              <>
                {row.activityTitle && at(row)}
                {/* Within one mounting period every activity used the same equipment. */}
                {equipmentName && !query.interval && <span>{equipmentName}</span>}
                {row.provisional && (
                  <span className="text-amber-800 dark:text-amber-300">{t('workshop.certainty.provisional')}</span>
                )}
                {row.suppressed && <span>{t('workshop.parts.source.assignedLegs')}</span>}
              </>
            ),
            notes: hasNotes(row) ? <EvidenceNotes row={row} /> : undefined,
          }
        })}
      />
      <LoadMore query={evidence} />
    </div>
  )
}

const countedElsewhere = (row: WorkshopEvidence) => !!row.firstActivityId && row.firstActivityId !== row.activityId
const hasNotes = (row: WorkshopEvidence) => countedElsewhere(row) || !!row.overrides?.length

function EvidenceNotes({ row }: { row: WorkshopEvidence }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  return (
    <>
      {row.firstActivityId && countedElsewhere(row) && (
        <Link to={partActivityHref(row.firstActivityId)} className={inlineLinkClass}>
          {t('workshop.parts.countedAtFirstActivity')}
        </Link>
      )}
      {!!row.overrides?.length && (
        <details>
          <summary className="cursor-pointer">{t('workshop.parts.overrides')}</summary>
          <ul className="ms-4 mt-2 list-disc space-y-1">
            {row.overrides.map(override => (
              <li key={override.assignmentId}>
                {override.roleKey}
                {override.distanceM !== undefined && (
                  <span> · {formatUsageMetric('distance_m', override.distanceM, units)}</span>
                )}
                {override.movingTimeS !== undefined && (
                  <span> · {formatUsageMetric('moving_time_s', override.movingTimeS, units)}</span>
                )}
              </li>
            ))}
          </ul>
        </details>
      )}
    </>
  )
}
