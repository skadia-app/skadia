// Elevation data status and details ("Höhendaten-Details").
import { useTranslation } from 'react-i18next'
import { DEMSettings } from '@/components/DEMSettings'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { CapBadge } from './CapBadge'

export function ElevationDetailsPanel() {
  const { t } = useTranslation()
  const { data: caps } = useCapabilities()
  const demAvailable = featureAvailable(caps, 'dem_correction')
  return (
    <div className="space-y-3">
      <div className="flex items-start justify-between gap-3">
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('settings.adminMapTiles.dem.description')}</p>
        <CapBadge
          status={demAvailable ? 'active' : 'warning'}
          label={
            demAvailable ? t('settings.adminMapTiles.dem.active') : t('settings.adminMapTiles.tileStatus.unavailable')
          }
        />
      </div>
      <DEMSettings />
      {!demAvailable && (
        <p className="text-xs text-amber-600 dark:text-amber-400 leading-relaxed">
          {t('settings.adminMapTiles.dem.missingArtifacts')}
        </p>
      )}
    </div>
  )
}
