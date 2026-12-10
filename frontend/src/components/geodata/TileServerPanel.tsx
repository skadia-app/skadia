// Tile server status (from its catalog) and the published tile sources ("Dienste").
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable, featureConfigured } from '@/lib/deploymentCapabilities'
import { getToken } from '@/lib/auth'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'
import { CapBadge, type CapBadgeStatus } from './CapBadge'

type TileStatus = 'loading' | 'ok' | 'unavailable'

const TILE_FEATURES = ['routing_tiles', 'system_layers_vector', 'offline_map'] as const

export function TileServerPanel() {
  const { t } = useTranslation()
  const { data: caps } = useCapabilities()
  const configured = TILE_FEATURES.some(f => featureConfigured(caps, f))
  const available = TILE_FEATURES.some(f => featureAvailable(caps, f))

  // The tile server is reached through the authenticated API tile proxy; its
  // catalog lists every published tile source under `tiles`.
  const catalogUrl = `${getTileBaseUrl()}/catalog`
  const [status, setStatus] = useState<TileStatus>('loading')
  const [sources, setSources] = useState<string[]>([])
  const [checkKey, setCheckKey] = useState(0)

  useEffect(() => {
    if (!available) {
      setStatus('unavailable')
      setSources([])
      return
    }
    let cancelled = false
    setStatus('loading')
    setSources([])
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
        setStatus('ok')
        if (json.tiles && typeof json.tiles === 'object') setSources(Object.keys(json.tiles).sort())
      })
      .catch(() => {
        if (!cancelled) setStatus('unavailable')
      })
    return () => {
      cancelled = true
    }
  }, [catalogUrl, checkKey, available])

  if (!configured) return null

  const badgeStatus: CapBadgeStatus = status === 'loading' ? 'loading' : status === 'ok' ? 'active' : 'warning'
  const badgeLabel =
    status === 'loading'
      ? t('settings.adminMapTiles.tileStatus.checking')
      : status === 'ok'
        ? t('settings.adminMapTiles.tileStatus.connected')
        : t('settings.adminMapTiles.tileStatus.unavailable')

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <h4 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
          {t('geodata.tileServer.title')}
        </h4>
        <div className="flex items-center gap-3 flex-wrap">
          <CapBadge status={badgeStatus} label={badgeLabel} />
          {available && status !== 'loading' && (
            <button
              type="button"
              onClick={() => setCheckKey(k => k + 1)}
              className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 underline underline-offset-2 cursor-pointer"
            >
              {t('common.retry')}
            </button>
          )}
        </div>
      </div>
      <p className="text-xs text-neutral-500 dark:text-neutral-400 leading-relaxed">
        {t('geodata.tileServer.description')}{' '}
        <code className="px-1 py-0.5 rounded bg-neutral-100 dark:bg-neutral-800 font-mono text-xs">/api/v1/tiles</code>.
      </p>
      <p className="text-xs text-neutral-400 dark:text-neutral-500 font-mono break-all">{catalogUrl}</p>
      {status === 'ok' && sources.length > 0 && (
        <div>
          <p className="text-xs font-medium text-neutral-600 dark:text-neutral-400 mb-1.5">
            {t('geodata.tileServer.sources', { count: sources.length })}
          </p>
          <ul className="space-y-1">
            {sources.map(src => (
              <li key={src} className="flex items-center gap-2 text-xs text-neutral-500 dark:text-neutral-400">
                <span className="h-1.5 w-1.5 rounded-full bg-emerald-500 flex-shrink-0" />
                <code className="font-mono">{src}</code>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  )
}
