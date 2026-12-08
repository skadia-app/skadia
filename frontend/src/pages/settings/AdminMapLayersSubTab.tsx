// Admin sub-tab "Karten-Layer": system map layers, their visibility, and the
// section "Kachel-Server und Offline-Karte" (tile server status, published
// tile sources, offline base map). Geodata areas live in the Daten tab.
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { MapLayersAdminSection } from '@/components/admin/MapLayersAdminSection'
import { SystemLayerVisibilityAdminSection } from '@/components/admin/SystemLayerVisibilityAdminSection'
import { OfflineMapSettings } from '@/components/OfflineMapSettings'
import { CapBadge, type CapBadgeStatus } from '@/components/geodata/CapBadge'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable, featureConfigured } from '@/lib/deploymentCapabilities'
import { getToken } from '@/lib/auth'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'

type TileStatus = 'loading' | 'ok' | 'unavailable'

/** Tile server status from its catalog, the published tile sources and the offline base map. */
function TileServerSection() {
  const { t } = useTranslation()
  const { data: caps } = useCapabilities()
  const offlineMapConfigured = featureConfigured(caps, 'offline_map')
  const offlineMapAvailable = featureAvailable(caps, 'offline_map')
  const tileProbeConfigured =
    featureConfigured(caps, 'routing_tiles') || featureConfigured(caps, 'system_layers_vector') || offlineMapConfigured
  const tileProbeAvailable =
    featureAvailable(caps, 'routing_tiles') || featureAvailable(caps, 'system_layers_vector') || offlineMapAvailable

  // Local vector-tile server served through the authenticated API tile proxy.
  // The tile server's catalog endpoint lists every published tile source under `tiles`.
  const catalogUrl = `${getTileBaseUrl()}/catalog`
  const [tileStatus, setTileStatus] = useState<TileStatus>('loading')
  const [tileSources, setTileSources] = useState<string[]>([])
  const [tileCheckKey, setTileCheckKey] = useState(0)

  useEffect(() => {
    if (!tileProbeAvailable) {
      setTileStatus('unavailable')
      setTileSources([])
      return
    }
    let cancelled = false
    setTileStatus('loading')
    setTileSources([])
    const token = getToken()
    fetch(catalogUrl, {
      cache: 'no-store',
      signal: AbortSignal.timeout(5000),
      ...(token ? { headers: { Authorization: `Bearer ${token}` } } : {}),
    })
      .then(r => {
        if (!r.ok) throw new Error(`HTTP ${r.status}`)
        return r.json()
      })
      .then((json: { tiles?: Record<string, unknown> | null }) => {
        if (cancelled) return
        setTileStatus('ok')
        if (json.tiles && typeof json.tiles === 'object') {
          setTileSources(Object.keys(json.tiles).sort())
        }
      })
      .catch(() => {
        if (!cancelled) setTileStatus('unavailable')
      })
    return () => {
      cancelled = true
    }
  }, [catalogUrl, tileCheckKey, tileProbeAvailable])

  if (!offlineMapConfigured && !tileProbeConfigured) return null

  const tileBadgeStatus: CapBadgeStatus =
    tileStatus === 'loading' ? 'loading' : tileStatus === 'ok' ? 'active' : 'warning'
  const tileBadgeLabel =
    tileStatus === 'loading'
      ? t('settings.adminMapTiles.tileStatus.checking')
      : tileStatus === 'ok'
        ? t('settings.adminMapTiles.tileStatus.connected')
        : t('settings.adminMapTiles.tileStatus.unavailable')

  return (
    <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-5">
      <div>
        <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
          {t('settings.adminMapTiles.offline.title')}
        </h3>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {t('settings.adminMapTiles.offline.description')}
        </p>
      </div>

      {/* Local vector-tile server (status fetched from its tile catalog) */}
      <div className="space-y-3">
        <div className="flex items-center justify-between gap-3 flex-wrap">
          <h4 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
            {t('settings.adminMapTiles.offline.tileServer')}
          </h4>
          <div className="flex items-center gap-3 flex-wrap">
            <CapBadge status={tileBadgeStatus} label={tileBadgeLabel} />
            {tileProbeAvailable && tileStatus !== 'loading' && (
              <button
                type="button"
                onClick={() => setTileCheckKey(k => k + 1)}
                className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 underline underline-offset-2 cursor-pointer"
              >
                {t('common.retry')}
              </button>
            )}
          </div>
        </div>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 leading-relaxed">
          {t('settings.adminMapTiles.offline.tileServerDescription')}{' '}
          <code className="px-1 py-0.5 rounded bg-neutral-100 dark:bg-neutral-800 font-mono text-xs">
            /api/v1/tiles
          </code>
          .
        </p>
        <p className="text-xs text-neutral-400 dark:text-neutral-500 font-mono break-all">{catalogUrl}</p>
        {tileStatus === 'ok' && tileSources.length > 0 && (
          <div>
            <p className="text-xs font-medium text-neutral-600 dark:text-neutral-400 mb-1.5">
              {t('settings.adminMapTiles.offline.tileSources', { count: tileSources.length })}
            </p>
            <ul className="space-y-1">
              {tileSources.map(src => (
                <li key={src} className="flex items-center gap-2 text-xs text-neutral-500 dark:text-neutral-400">
                  <span className="h-1.5 w-1.5 rounded-full bg-emerald-500 flex-shrink-0" />
                  <code className="font-mono">{src}</code>
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>

      {/* PMTiles offline base map */}
      <div className="space-y-3 pt-4 border-t border-neutral-200 dark:border-neutral-700">
        <div>
          <h4 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
            {t('settings.adminMapTiles.offline.basemap')}
          </h4>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
            {t('settings.adminMapTiles.offline.basemapDescription')}
          </p>
        </div>
        {offlineMapAvailable ? (
          <OfflineMapSettings />
        ) : (
          <p className="text-xs text-amber-600 dark:text-amber-400 leading-relaxed">
            {t('settings.adminMapTiles.offline.missingArtifacts')}
          </p>
        )}
      </div>
    </section>
  )
}

export default function AdminMapLayersSubTab() {
  return (
    <div className="space-y-6">
      <MapLayersAdminSection />
      <SystemLayerVisibilityAdminSection />
      <TileServerSection />
    </div>
  )
}
