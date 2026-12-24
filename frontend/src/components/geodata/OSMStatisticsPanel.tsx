// Counts of the imported map data per category ("Statistik").
import { useTranslation } from 'react-i18next'
import type { OSMStatus } from '@/api/osm'
import { osmCategoryLabel } from '@/lib/osmCategoryLabels'
import { fmtNumber } from '@/lib/format'

function OsmStatCard({ value, label }: { value: number; label: string }) {
  return (
    <div className="bg-neutral-50 dark:bg-neutral-800/50 rounded-lg py-2 px-1">
      <div className="text-base font-bold text-neutral-900 dark:text-neutral-100">{fmtNumber(value)}</div>
      <div className="text-xs text-neutral-500 dark:text-neutral-400">{label}</div>
    </div>
  )
}

function StatGroup({ title, items }: { title: string; items: { value: number; label: string }[] }) {
  if (items.length === 0) return null
  return (
    <div>
      <p className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wide mb-2">
        {title}
      </p>
      <div className="grid grid-cols-3 gap-2 text-center">
        {items.map(item => (
          <OsmStatCard key={item.label} value={item.value} label={item.label} />
        ))}
      </div>
    </div>
  )
}

export function OSMStatisticsPanel({ status }: { status: OSMStatus }) {
  const { t } = useTranslation()
  const counted = (pairs: [number, string][]) =>
    pairs.filter(([value]) => value > 0).map(([value, label]) => ({ value, label }))
  const k = 'settings.adminMapTiles.osm.stats'
  return (
    <div className="space-y-3">
      <StatGroup
        title={t(`${k}.pois`)}
        items={Object.entries(status.categories ?? {}).map(([key, count]) => ({
          value: count,
          label: osmCategoryLabel(key),
        }))}
      />
      <StatGroup
        title={t(`${k}.paths`)}
        items={counted([
          [status.ways, t(`${k}.ways`)],
          [status.routes, t(`${k}.routes`)],
          [status.lifts, t(`${k}.lifts`)],
          [status.pistes, t(`${k}.pistes`)],
          [status.railways, t(`${k}.railways`)],
        ])}
      />
      <StatGroup
        title={t(`${k}.areas`)}
        items={counted([
          [status.waterways, t(`${k}.waterways`)],
          [status.forests, t(`${k}.forests`)],
          [status.glaciers, t(`${k}.glaciers`)],
          [status.wetlands, t(`${k}.wetlands`)],
          [status.boundaries, t(`${k}.boundaries`)],
          [status.landuse, t(`${k}.landuse`)],
        ])}
      />
      {!status.has_data && (
        <p className="text-xs text-neutral-400 dark:text-neutral-500 text-center py-2">
          {t('settings.adminMapTiles.osm.empty')}
        </p>
      )}
    </div>
  )
}
