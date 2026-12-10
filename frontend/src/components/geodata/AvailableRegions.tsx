// Settings → "Karte & Geodaten": the areas this server provides geodata for,
// shown to every user, and the admin-only hint pointing to the Daten tab.
import { useQuery } from '@tanstack/react-query'
import { Trans, useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { Check, Minus } from 'lucide-react'
import { SettingsSection } from '@/components/ui/SettingsSection'
import {
  type AvailableGeoArea,
  GEODATA_AVAILABLE_AREAS_KEY,
  GEO_FEATURE_CAPABILITY,
  type GeoFeature,
  fetchAvailableGeoAreas,
} from '@/api/geodata'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureConfigured } from '@/lib/deploymentCapabilities'
import { useUser } from '@/providers/UserProvider'
import AreaRequestsSection from './AreaRequestsSection'
import { areaName, featureLabel, formatDate } from './geodataLabels'

/** Link target of the admin hint: the Daten sub-tab. */
export const GEODATA_ADMIN_PATH = '/settings?tab=admin&section=data'

const ROUTING_FEATURES: readonly GeoFeature[] = ['routing_brouter', 'routing_badrouter']

/** Whether the deployment offers any geodata feature at all. */
function useGeodataConfigured(): boolean {
  const { data: caps } = useCapabilities()
  return Object.values(GEO_FEATURE_CAPABILITY).some(key => featureConfigured(caps, key))
}

function Availability({ ok, label }: { ok: boolean; label: string }) {
  const { t } = useTranslation()
  const state = ok ? t('geodata.available.available') : t('geodata.available.unavailable')
  return (
    <span className="inline-flex items-center" title={`${label}: ${state}`}>
      {ok ? (
        <Check size={16} className="text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
      ) : (
        <Minus size={16} className="text-neutral-400 dark:text-neutral-500" aria-hidden="true" />
      )}
      <span className="sr-only">{state}</span>
    </span>
  )
}

interface NamedArea {
  area: AvailableGeoArea
  name: string
}

/** Areas with their names in the UI language, sorted by name. */
function sortedByName(areas: readonly AvailableGeoArea[], locale: string): NamedArea[] {
  return areas.map(area => ({ area, name: areaName(area) })).sort((a, b) => a.name.localeCompare(b.name, locale))
}

/**
 * Section "Verfügbare Gebiete auf diesem Server": per area whether analyses
 * ("Auswertung" = map data) and route planning (a routing feature) work,
 * whether its offline map is ready, and the date of its map data.
 */
export default function AvailableRegions() {
  const { t, i18n } = useTranslation()
  const configured = useGeodataConfigured()
  const { data, isLoading, isError } = useQuery({
    queryKey: GEODATA_AVAILABLE_AREAS_KEY,
    queryFn: fetchAvailableGeoAreas,
    enabled: configured,
  })

  if (!configured) return null

  const areas = sortedByName(data ?? [], i18n.language)
  const analysisLabel = t('geodata.available.analysis')
  const routingLabel = t('geodata.available.routing')
  const offlineLabel = featureLabel('offline_map')

  return (
    <>
      <SettingsSection title={t('geodata.available.title')} description={t('geodata.available.description')}>
        {isLoading ? (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('common.loading')}</p>
        ) : isError ? (
          <p className="text-sm text-amber-600 dark:text-amber-400">{t('geodata.available.loadError')}</p>
        ) : areas.length === 0 ? (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('geodata.available.empty')}</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="border-b border-neutral-200 dark:border-neutral-800 text-xs text-neutral-500 dark:text-neutral-400">
                  <th scope="col" className="text-left font-medium pb-2 pr-4">
                    {t('geodata.available.area')}
                  </th>
                  <th scope="col" className="text-center font-medium pb-2 px-4">
                    {analysisLabel}
                  </th>
                  <th scope="col" className="text-center font-medium pb-2 px-4">
                    {routingLabel}
                  </th>
                  <th scope="col" className="text-center font-medium pb-2 px-4">
                    {offlineLabel}
                  </th>
                  <th scope="col" className="text-left font-medium pb-2 pl-4">
                    {t('geodata.available.asOf')}
                  </th>
                </tr>
              </thead>
              <tbody>
                {areas.map(({ area, name }, i) => (
                  <tr
                    // Labels are not unique (two rectangles may share one), and users get no ids.
                    key={`${area.label}-${i}`}
                    className="border-b last:border-0 border-neutral-100 dark:border-neutral-800/60"
                  >
                    <th scope="row" className="text-left font-medium py-2 pr-4 text-neutral-900 dark:text-neutral-100">
                      {name}
                    </th>
                    <td className="py-2 px-4 text-center">
                      <Availability ok={area.features.includes('osm_data')} label={analysisLabel} />
                    </td>
                    <td className="py-2 px-4 text-center">
                      <Availability ok={area.features.some(f => ROUTING_FEATURES.includes(f))} label={routingLabel} />
                    </td>
                    <td className="py-2 px-4 text-center">
                      <Availability ok={area.features.includes('offline_map')} label={offlineLabel} />
                    </td>
                    <td className="py-2 pl-4 text-neutral-500 dark:text-neutral-400 tabular-nums">
                      {formatDate(area.source_timestamp)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </SettingsSection>
      <AreaRequestsSection />
    </>
  )
}

/** Footer hint of the map settings, for admins only: areas are managed in the Daten tab. */
export function GeodataAdminHint() {
  const { isAdmin } = useUser()
  const configured = useGeodataConfigured()
  if (!isAdmin || !configured) return null
  return (
    <p className="text-sm text-neutral-500 dark:text-neutral-400">
      <Trans
        i18nKey="geodata.available.adminHint"
        components={{ a: <Link to={GEODATA_ADMIN_PATH} className="text-accent-DEFAULT hover:underline" /> }}
      />
    </p>
  )
}
