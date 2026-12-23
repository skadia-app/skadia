import { useState } from 'react'
import { ChevronRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { WorkshopInterval, WorkshopMetric, WorkshopFilters, WorkshopTotals, WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { compareChangeInstants } from './changeTimeValue'
import { CertaintyNotes } from './CertaintyNotes'
import { formatWorkshopReading, formatWorkshopTotal, sumReadings } from './format'
import { formatUsageMetric, readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { startUnknown } from './mountedSpan'
import { PartEvidence } from './PartEvidence'
import { type AssemblySetup, partFieldValues } from './partFields'
import { preferredPartMetrics } from './partPresentation'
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
  setups = [],
  onSelectPart,
  onEdit,
}: {
  row: WorkshopRow
  query: WorkshopFilters
  equipmentNames?: ReadonlyMap<string, string>
  zone: string
  selection: WorkshopSelection
  /** Where the part sits today, below its equipment. */
  place?: { parent?: string; position?: string }
  /** Settings of the assembly the part belongs to, e.g. how its wheel holds air. */
  setups?: readonly AssemblySetup[]
  onSelectPart?: (partId: string) => void
  /** Opens the editor for the part's master data and opening balances. */
  onEdit?: () => void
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
      <UsageByEquipment row={row} spans={spans.view?.intervals ?? []} equipmentNames={equipmentNames} />
      <PartFields row={row} setups={setups} onSelectPart={onSelectPart} />
      {onEdit && (
        <button type="button" className={`${secondaryClass} w-full`} onClick={onEdit}>
          {t('workshop.parts.editMasterData')}
        </button>
      )}
    </div>
  )
}

/** Lifetime usage split by the equipment the part was mounted on. */
function UsageByEquipment({
  row,
  spans,
  equipmentNames,
}: {
  row: WorkshopRow
  spans: readonly WorkshopInterval[]
  equipmentNames?: ReadonlyMap<string, string>
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  // Days of use do not add up over spans: two of them can share a day.
  const metrics = preferredPartMetrics(row.definition?.defaults?.metrics)
    .filter(metric => metric !== 'use_days')
    .slice(0, 3)
  const byGear = new Map<string, WorkshopTotals[]>()
  for (const span of spans) byGear.set(span.gearId, [...(byGear.get(span.gearId) ?? []), span.totals])
  if (!byGear.size) return null
  return (
    <section className="space-y-1 border-t border-neutral-200 pt-3 dark:border-neutral-800">
      <h3 className="text-sm font-semibold">{t('workshop.parts.usageByEquipment')}</h3>
      <ul className="divide-y divide-neutral-200 text-sm dark:divide-neutral-800">
        {[...byGear].map(([gearId, totals]) => (
          <li key={gearId} className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 py-1.5">
            <span className="min-w-0 wrap-anywhere">
              {equipmentNames?.get(gearId) ?? t('workshop.parts.otherEquipment')}
              {gearId === row.today.gearId && (
                <span className="ms-2 whitespace-nowrap rounded-full bg-emerald-50 px-2 py-0.5 text-xs font-medium text-emerald-800 dark:bg-emerald-950/50 dark:text-emerald-300">
                  {t('workshop.parts.mountedNow')}
                </span>
              )}
            </span>
            <span className="text-xs tabular-nums text-neutral-700 dark:text-neutral-300">
              {metrics
                .flatMap(metric => {
                  const sum = sumReadings(totals.flatMap(total => total[metric] ?? []))
                  return sum ? formatWorkshopReading(metric, sum, units) : []
                })
                .join(' · ')}
            </span>
          </li>
        ))}
      </ul>
    </section>
  )
}

/** Technical fields, own fields and assembly settings of the part. */
function PartFields({
  row,
  setups,
  onSelectPart,
}: {
  row: WorkshopRow
  setups: readonly AssemblySetup[]
  onSelectPart?: (partId: string) => void
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const fields = partFieldValues(schema, row, t, language)
  if (!fields.length && !setups.length) return null
  return (
    <dl className="divide-y divide-neutral-200 border-t border-neutral-200 text-sm dark:divide-neutral-800 dark:border-neutral-800">
      {setups.map(setup => (
        <div key={setup.key} className="flex flex-wrap items-baseline justify-between gap-x-3 py-1.5">
          <dt className="text-neutral-600 dark:text-neutral-400">{setup.label}</dt>
          <dd className="font-medium">
            {setup.part && onSelectPart ? (
              <button
                type="button"
                className={`inline-flex items-center gap-0.5 ${inlineLinkClass}`}
                aria-label={t('workshop.parts.openSetupPart', { value: setup.value, name: setup.part.name })}
                onClick={() => setup.part && onSelectPart(setup.part.target.id)}
              >
                {setup.value}
                <ChevronRight className="size-4" aria-hidden="true" />
              </button>
            ) : (
              setup.value
            )}
          </dd>
        </div>
      ))}
      {fields.map(field => (
        <div key={field.key} className="flex flex-wrap items-baseline justify-between gap-x-3 py-1.5">
          <dt className="text-neutral-600 dark:text-neutral-400">{field.label}</dt>
          <dd className="font-medium wrap-anywhere">{field.value}</dd>
        </div>
      ))}
    </dl>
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
