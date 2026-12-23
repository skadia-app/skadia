import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, WorkshopFilters, WorkshopTotals, WorkshopRow } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { compareChangeInstants } from './changeTimeValue'
import { CertaintyNotes } from './CertaintyNotes'
import { formatWorkshopTotal } from './format'
import { formatUsageMetric, readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { startUnknown } from './mountedSpan'
import { PartEvidence } from './PartEvidence'
import { secondaryClass, inlineLinkClass } from './controls'
import { partDate } from './dates'
import type { WorkshopSelection } from './selection'
import { useRecords } from './useRecords'
import { UsagePeriod } from './WorkshopRange'

type UsageScope = 'period' | 'lifetime' | 'mount' | 'direct'

export function PartUsage({
  row,
  query,
  equipmentNames,
  zone,
  selection,
  place,
}: {
  row: WorkshopRow
  query: WorkshopFilters
  equipmentNames?: ReadonlyMap<string, string>
  zone: string
  selection: WorkshopSelection
  /** Where the part sits today, below its equipment. */
  place?: { parent?: string; position?: string }
}) {
  const { t, i18n } = useTranslation()
  // Without a period the whole usage comes first; it is the only total that contains the opening balance.
  const [scope, setScope] = useState<UsageScope>(selection.selection.preset === 'all' ? 'lifetime' : 'period')
  const [metric, setMetric] = useState<WorkshopMetric>()
  const [showEvidence, setShowEvidence] = useState(false)
  const spans = useRecords({ view: 'part', part: row.target.id, section: 'intervals' }, true, true)
  const { gearId, since, directSince } = row.today
  // A part fitted straight to its equipment, or together with its assembly, has one span, not two.
  const sameSpan = !!since && !!directSince && compareChangeInstants(since, directSince) === 0
  const gearName = gearId && (equipmentNames?.get(gearId) ?? t('workshop.parts.otherEquipment'))
  const spanLabel = (start: string, ...where: (string | undefined)[]) => {
    const date = partDate(start, zone, i18n.language)
    const known = !startUnknown({ start }, spans.view?.takenOverAt)
    return [
      ...where,
      t('workshop.parts.since', { date: known ? date : t('workshop.parts.timeline.earlier', { date }) }),
    ]
      .filter(Boolean)
      .join(' · ')
  }
  const totals: Record<UsageScope, WorkshopTotals | undefined> = {
    lifetime: row.lifetime,
    period: row.totals,
    mount: row.sinceMount,
    direct: sameSpan ? undefined : row.sinceDirect,
  }
  const current = totals[scope] ?? row.totals
  const mountedEvidence =
    row.today.since && row.today.gearId
      ? { view: 'part' as const, part: row.target.id, gear: row.today.gearId, interval: row.today.since }
      : undefined
  const evidenceQuery = {
    period: query,
    lifetime: { view: 'part' as const, part: row.target.id },
    mount: mountedEvidence,
    direct: undefined,
  }[scope]
  const caption = {
    period: query.gear && equipmentNames?.get(query.gear),
    lifetime: undefined,
    mount: since && spanLabel(since, gearName, ...(sameSpan || !directSince ? [place?.parent, place?.position] : [])),
    direct: directSince && spanLabel(directSince, place?.parent, place?.position),
  }[scope]
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap gap-1">
        {(Object.keys(totals) as UsageScope[])
          .filter(key => totals[key])
          .map(key => (
            <button
              type="button"
              key={key}
              className={`${secondaryClass} ${scope === key ? 'bg-accent-DEFAULT/10 text-accent-DEFAULT dark:bg-accent-DEFAULT/15' : ''}`}
              aria-pressed={scope === key}
              onClick={() => {
                setScope(key)
                setMetric(undefined)
                setShowEvidence(false)
              }}
            >
              {t(`workshop.parts.usage.${key}`)}
            </button>
          ))}
      </div>
      {scope === 'period' && <UsagePeriod state={selection} zone={zone} />}
      {caption && <p className="wrap-anywhere text-sm text-neutral-600 dark:text-neutral-400">{caption}</p>}
      <PartTotals
        totals={current}
        zone={zone}
        onSelect={
          evidenceQuery
            ? key => {
                setMetric(key)
                setShowEvidence(true)
              }
            : undefined
        }
      />
      {evidenceQuery && (
        <button
          type="button"
          className={secondaryClass}
          aria-expanded={showEvidence}
          onClick={() => {
            setShowEvidence(value => !value)
            setMetric(undefined)
          }}
        >
          {t('workshop.parts.evidence')}
        </button>
      )}
      {showEvidence && evidenceQuery && (
        <PartEvidence query={evidenceQuery} equipmentNames={equipmentNames} metric={metric} />
      )}
    </div>
  )
}

function PartTotals({
  totals,
  zone,
  onSelect,
}: {
  totals: WorkshopTotals
  zone: string
  onSelect?: (metric: WorkshopMetric) => void
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  return (
    <dl className="grid grid-cols-2 gap-3 tabular-nums sm:grid-cols-3">
      {readingMetrics.map(metric => {
        const counter = totals[metric]
        if (!counter) return null
        return (
          <div className="min-w-0 text-xs" key={metric}>
            <dt className="text-neutral-600 dark:text-neutral-400">{t(usageMetricLabels[metric])}</dt>
            <dd className="text-sm font-semibold">
              {onSelect ? (
                <button
                  type="button"
                  className={inlineLinkClass}
                  aria-label={t('workshop.parts.evidenceFor', { metric: t(usageMetricLabels[metric]) })}
                  // The activities behind the days of use are the uses.
                  onClick={() => onSelect(metric === 'use_days' ? 'activity_count' : metric)}
                >
                  {formatWorkshopTotal(metric, totals, units)}
                </button>
              ) : (
                formatWorkshopTotal(metric, totals, units)
              )}
            </dd>
            {counter.opening && (
              <dd>
                {t('workshop.parts.opening', {
                  value: formatUsageMetric(metric, counter.opening.value, units),
                  date: partDate(counter.opening.at, zone, units.options.locale),
                })}
              </dd>
            )}
            {counter.unattributed !== 0 && (
              <dd>
                {t('workshop.parts.unattributed', {
                  value: formatUsageMetric(metric, counter.unattributed, units),
                })}
              </dd>
            )}
            {counter.confirmed !== undefined && (
              <dd>{t('workshop.parts.confirmed', { value: formatUsageMetric(metric, counter.confirmed, units) })}</dd>
            )}
            <dd>
              <CertaintyNotes reading={counter} minimum={formatUsageMetric(metric, counter.minimum, units)} />
            </dd>
          </div>
        )
      })}
    </dl>
  )
}
