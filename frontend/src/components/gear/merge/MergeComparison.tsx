import { useTranslation } from 'react-i18next'
import type { MergeRecord, MergeReference, MergeSummary } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useDuplicateNameDetails } from '../workshop/equipmentNames'
import { formatWorkshopTotal } from '../workshop/format'
import { mutedClass } from '../workshop/controls'
import { readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { partDate } from '../workshop/dates'
import { nameOf } from '../workshop/rows'

export interface MergeNames {
  source: string
  primary: string
}

/** Names both records so that they stay apart even when they share a name. */
export function useMergeNames(summary?: MergeSummary): MergeNames | undefined {
  const records = summary ? [summary.source, summary.primary] : []
  const details = useDuplicateNameDetails(
    records.filter(record => record.target.kind === 'gear').map(record => ({ ...record, id: record.target.id })),
  )
  if (!summary) return undefined
  const name = (record: MergeRecord) => {
    const detail = !record.number && details.get(record.target.id)
    return detail ? `${record.name} (${detail})` : nameOf(record)
  }
  return { source: name(summary.source), primary: name(summary.primary) }
}

const references: readonly MergeReference[] = [
  'activities',
  'parts',
  'maintenance',
  'measurements',
  'tasks',
  'costs',
  'documents',
  'setups',
  'rotations',
  'rules',
]

/** Both records of a merge side by side, what the remaining one takes over and its new totals. */
export function MergeComparison({
  summary,
  names,
  zone,
}: {
  summary: MergeSummary
  names: MergeNames
  /** The zone of the workshop days; accounts without a workshop see the days of the browser. */
  zone?: string
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const { source, primary, result, keepsAlias } = summary
  const usages = result ? [source, primary, result] : [source, primary]
  const metrics = readingMetrics.filter(metric => usages.some(usage => (usage.totals[metric]?.value ?? 0) > 0))
  const day = (value?: string) => (value ? partDate(value, zone, i18n.language) : t('gearPages.merge.neverUsed'))
  // Totals without activities behind them do not survive the recount of a direct merge.
  const recounted =
    !keepsAlias &&
    !!result &&
    metrics.some(metric => {
      const before = Math.max(source.totals[metric]?.value ?? 0, primary.totals[metric]?.value ?? 0)
      return (result.totals[metric]?.value ?? 0) < Math.floor(before)
    })
  const moved = references.filter(kind => (summary.moved[kind] ?? 0) > 0)
  const cell = 'py-1.5 ps-1.5 text-end align-top wrap-anywhere'

  return (
    <section className="space-y-3 text-sm" aria-label={t('gearPages.merge.comparison')}>
      <table className="w-full table-fixed text-xs sm:text-sm">
        <thead>
          <tr className="align-top">
            <td className="w-[28%]" />
            {[
              { record: source, name: names.source, role: t('gearPages.merge.goes') },
              { record: primary, name: names.primary, role: t('gearPages.merge.stays') },
            ].map(({ record, name, role }) => (
              <th key={record.target.id} scope="col" className="pb-2 ps-1.5 text-end font-medium wrap-anywhere">
                {name}
                <span className="block font-normal text-neutral-600 dark:text-neutral-400">
                  {[record.brand, record.model].filter(Boolean).join(' ')}
                </span>
                <span
                  className={`block ${record === primary ? 'font-semibold text-accent-DEFAULT' : 'font-normal text-neutral-600 dark:text-neutral-400'}`}
                >
                  {role}
                </span>
              </th>
            ))}
            {result && (
              <th scope="col" className="pb-2 ps-1.5 text-end font-medium wrap-anywhere">
                {t('gearPages.merge.after')}
              </th>
            )}
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
          <tr>
            <th scope="row" className="py-1.5 text-start align-top font-normal wrap-anywhere">
              {t('gearPages.merge.lastUse')}
            </th>
            {usages.map((usage, index) => (
              <td key={index} className={cell}>
                {day(usage.lastUsedAt)}
              </td>
            ))}
          </tr>
          {metrics.map(metric => (
            <tr key={metric}>
              <th scope="row" className="py-1.5 text-start align-top font-normal wrap-anywhere">
                {t(usageMetricLabels[metric])}
              </th>
              {usages.map((usage, index) => (
                <td key={index} className={`${cell} tabular-nums ${index === 2 ? 'font-medium' : ''}`}>
                  {formatWorkshopTotal(metric, usage.totals, units)}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      {summary.sharedActivities > 0 && (
        <p>{t('gearPages.merge.sharedActivities', { count: summary.sharedActivities })}</p>
      )}
      {recounted && <p>{t('gearPages.merge.recounted')}</p>}
      {moved.length > 0 && (
        <p>
          {t('gearPages.merge.takesOver', { name: names.primary })}{' '}
          {new Intl.ListFormat(i18n.language).format(
            moved.map(kind => t(`gearPages.merge.moved.${kind}`, { count: summary.moved[kind] ?? 0 })),
          )}
        </p>
      )}
      <p className={mutedClass}>{t(`gearPages.merge.${keepsAlias ? 'alias' : 'removed'}`, { ...names })}</p>
    </section>
  )
}
