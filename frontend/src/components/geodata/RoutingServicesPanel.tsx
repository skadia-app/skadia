// Routing services and capability badges ("Dienste").
import { useTranslation } from 'react-i18next'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { CapBadge } from './CapBadge'

export function RoutingServicesPanel() {
  const { t } = useTranslation()
  const { data: caps, isLoading } = useCapabilities()
  if (isLoading) {
    return <p className="text-xs text-neutral-400">{t('settings.adminMapTiles.checkingAvailability')}</p>
  }
  const brouterAvailable = featureAvailable(caps, 'brouter')
  const badrouterAvailable = featureAvailable(caps, 'badrouter')
  const badges: { key: string; label: string; active: boolean }[] = [
    { key: 'brouter', label: 'BRouter', active: brouterAvailable },
    { key: 'badrouter', label: 'BadRouter', active: badrouterAvailable },
    {
      key: 'isochrone',
      label: t('settings.adminMapTiles.capabilities.isochrone'),
      active: featureAvailable(caps, 'isochrone'),
    },
    {
      key: 'dem',
      label: t('settings.adminMapTiles.capabilities.demCorrection'),
      active: featureAvailable(caps, 'dem_correction'),
    },
    {
      key: 'surface',
      label: t('settings.adminMapTiles.capabilities.surfaceEnrichment'),
      active: featureAvailable(caps, 'surface_enrichment'),
    },
    {
      key: 'suggestion',
      label: t('settings.adminMapTiles.capabilities.routeSuggestion'),
      active: featureAvailable(caps, 'route_suggestion'),
    },
    {
      key: 'offline',
      label: t('settings.adminMapTiles.capabilities.offlineMap'),
      active: featureAvailable(caps, 'offline_map'),
    },
  ]
  return (
    <>
      <div className="flex flex-wrap gap-2">
        {badges.map(b => (
          <CapBadge key={b.key} status={b.active ? 'active' : 'inactive'} label={b.label} />
        ))}
      </div>
      {!brouterAvailable && !badrouterAvailable && (
        <p className="text-xs text-amber-600 dark:text-amber-400 leading-relaxed">
          {t('settings.adminMapTiles.routing.unavailableHint')}
        </p>
      )}
    </>
  )
}
