import { useTranslation } from 'react-i18next'
import type { Gear, GearCosts } from '@/api/types'
import { formatDuration } from '@/lib/utils'
import GearDocumentSection from '@/components/GearDocumentSection'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { weightText } from '@/lib/technicalUnits'
import { costPerDistance } from '@/lib/units'
import { formatMoney } from '@/lib/currency'
import { gearCard, gearCardHeader, gearCardTitle } from './gearCard'
import { GearImagesSection } from './GearImages'

export default function GearDataTab({ gear, costSummary }: { gear: Gear; costSummary: GearCosts | null }) {
  const { t, i18n } = useTranslation()
  const { options, formatDistance, formatElevationGain, formatElevationLoss } = useUnitFormatters()
  return (
    <>
      {/* Descent is a lead metric for ski and downhill-MTB gear; keep it
            visible at the same level as ascent so neither hides in a sub-tab. */}
      <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-4">
        <StatCard label={t('gearPages.metrics.distance')} value={formatDistance(gear.total_distance_m)} />
        <StatCard
          label={t('gearPages.metrics.elevationGain')}
          value={formatElevationGain(gear.total_elevation_gain_m) ?? '—'}
        />
        <StatCard
          label={t('gearPages.metrics.elevationLoss')}
          value={formatElevationLoss(gear.total_elevation_loss_m) ?? '—'}
        />
        <StatCard label={t('gearPages.metrics.time')} value={formatDuration(gear.total_time_s)} />
        <StatCard label={t('gearPages.metrics.activities')} value={String(gear.total_activities)} />
      </div>

      {gear.weight_g != null && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
          <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
            {t('gearPages.form.weight')}
          </h3>
          <p className="text-sm text-neutral-600 dark:text-neutral-400">
            {weightText(gear.weight_g, options.units, i18n.language)}
          </p>
        </div>
      )}

      {gear.notes && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
          <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
            {t('gearPages.form.notes')}
          </h3>
          <p className="text-sm text-neutral-600 dark:text-neutral-400 whitespace-pre-wrap">{gear.notes}</p>
        </div>
      )}

      <GearImagesSection gearId={gear.id} />
      <GearDocumentSection gearId={gear.id} />

      <GearCostCard costSummary={costSummary} />
    </>
  )
}

/** Total and unit costs; nothing without any recorded cost, and no total across currencies. */
function GearCostCard({ costSummary }: { costSummary: GearCosts | null }) {
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  if (costSummary === 'mixedCurrencies')
    return (
      <section className={gearCard}>
        <div className={gearCardHeader}>
          <h2 className={gearCardTitle}>{t('gearPages.costs.title')}</h2>
        </div>
        <p className="p-4 text-sm">{t('gearPages.costs.mixedCurrencies')}</p>
      </section>
    )
  if (!costSummary || costSummary.total_cost <= 0) return null
  const { cost: distanceCost, distance } = costPerDistance(costSummary.cost_per_km ?? undefined, unitOptions.units)
  return (
    <section className={gearCard}>
      <div className={gearCardHeader}>
        <h2 className={gearCardTitle}>{t('gearPages.costs.title')}</h2>
      </div>
      <div className="grid grid-cols-1 gap-4 p-4 sm:grid-cols-3">
        <div>
          <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{t('gearPages.costs.total')}</div>
          <div className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">
            {formatMoney(costSummary.total_cost, costSummary.currency, unitOptions.locale)}
          </div>
        </div>
        {distanceCost !== undefined && (
          <div>
            <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
              {t('gearPages.costs.perDistanceUnit', { unit: distance })}
            </div>
            <div className="text-lg font-semibold text-neutral-700 dark:text-neutral-300">
              {formatMoney(distanceCost, costSummary.currency, unitOptions.locale)}
            </div>
          </div>
        )}
        {costSummary.cost_per_hour != null && (
          <div>
            <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{t('gearPages.costs.perHour')}</div>
            <div className="text-lg font-semibold text-neutral-700 dark:text-neutral-300">
              {formatMoney(costSummary.cost_per_hour, costSummary.currency, unitOptions.locale)}
            </div>
          </div>
        )}
      </div>
    </section>
  )
}

function StatCard({ label, value }: { label: string; value: string | null }) {
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
      <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{label}</div>
      <div className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">
        {value ?? '\u2014'}
      </div>
    </div>
  )
}
