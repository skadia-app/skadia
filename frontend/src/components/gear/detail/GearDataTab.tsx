import { useTranslation } from 'react-i18next'
import type { Gear, GearCostSummary } from '@/api/types'
import { formatDuration } from '@/lib/utils'
import GearDocumentSection from '@/components/GearDocumentSection'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { distanceInputUnit } from '@/lib/units'
import { GearImagesSection } from './GearImages'

export default function GearDataTab({ gear, costSummary }: { gear: Gear; costSummary: GearCostSummary | null }) {
  const { t } = useTranslation()
  const { formatDistance, formatElevationGain, formatElevationLoss, options: unitOptions } = useUnitFormatters()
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
          <p className="text-sm text-neutral-600 dark:text-neutral-400">{gear.weight_g} g</p>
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

      {costSummary && costSummary.total_cost > 0 && (
        <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-6 space-y-4">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('gearPages.costs.title')}</h2>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
            <div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{t('gearPages.costs.total')}</div>
              <div className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">
                {costSummary.total_cost.toFixed(2)} {costSummary.currency}
              </div>
            </div>
            {costSummary.cost_per_km != null && (
              <div>
                <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                  {t('gearPages.costs.perDistanceUnit', { unit: distanceInputUnit(unitOptions.units) })}
                </div>
                <div className="text-lg font-semibold text-neutral-700 dark:text-neutral-300">
                  {(unitOptions.units === 'imperial'
                    ? costSummary.cost_per_km * 1.609344
                    : costSummary.cost_per_km
                  ).toFixed(3)}{' '}
                  {costSummary.currency}/{distanceInputUnit(unitOptions.units)}
                </div>
              </div>
            )}
            {costSummary.cost_per_hour != null && (
              <div>
                <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                  {t('gearPages.costs.perHour')}
                </div>
                <div className="text-lg font-semibold text-neutral-700 dark:text-neutral-300">
                  {costSummary.cost_per_hour.toFixed(2)} {costSummary.currency}/h
                </div>
              </div>
            )}
          </div>
        </section>
      )}
    </>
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
