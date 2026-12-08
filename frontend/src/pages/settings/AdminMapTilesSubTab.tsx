// Admin sub-tab bundling all map/tiles admin sections.
// Sections in order (grouped by data flow: raw geodata first, derived layers next):
//   1. MapLayersAdminSection             — system layer CRUD
//   2. SystemLayerVisibilityAdminSection — overlay-key toggles
//   3. Routing services                  — capability badges (RoutingServicesPanel)
//   4. OSM geodata                       — stats, regions, scheduler, primary-action row
//   5. Elevation data (DEM)              — coverage + bottom-anchored download action
//   6. Offline map                       — combined tile server + PMTiles card
import { useEffect, useState } from 'react'
import { useQuery, useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { MapLayersAdminSection } from '@/components/admin/MapLayersAdminSection'
import { SystemLayerVisibilityAdminSection } from '@/components/admin/SystemLayerVisibilityAdminSection'
import { OfflineMapSettings } from '@/components/OfflineMapSettings'
import { OSMRegionManager, type OSMRegionManagerBatchUpdateProps } from '@/components/OSMRegionManager'
import OSMImportModal from '@/components/OSMImportModal'
import { CapBadge, type CapBadgeStatus } from '@/components/geodata/CapBadge'
import { ElevationDetailsPanel } from '@/components/geodata/ElevationDetailsPanel'
import { OSMStatisticsPanel } from '@/components/geodata/OSMStatisticsPanel'
import { RoutingServicesPanel } from '@/components/geodata/RoutingServicesPanel'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable, featureConfigured } from '@/lib/deploymentCapabilities'
import { useToast } from '@/lib/toast'
import { getToken } from '@/lib/auth'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'
import {
  fetchOSMStatus,
  importLifts,
  fetchOSMRegionStatus,
  getOSMSchedule,
  setOSMSchedule,
  type OSMSchedule,
} from '@/api/osm'

// ── Main component ───────────────────────────────────────────────────────────

export default function AdminMapTilesSubTab() {
  const { t, i18n } = useTranslation()
  const { addToast } = useToast()

  // Capabilities (powers routing-service badges + DEM badge)
  const { data: caps } = useCapabilities()
  const osmImportConfigured = featureConfigured(caps, 'osm_import')
  const osmImportAvailable = featureAvailable(caps, 'osm_import')
  const osmImportEnabled = osmImportConfigured
  const demConfigured = featureConfigured(caps, 'dem_correction')
  const offlineMapConfigured = featureConfigured(caps, 'offline_map')
  const offlineMapAvailable = featureAvailable(caps, 'offline_map')
  const segmentLiftImportAvailable = featureAvailable(caps, 'segment_osm_lift_import')
  const tileProbeConfigured =
    featureConfigured(caps, 'routing_tiles') || featureConfigured(caps, 'system_layers_vector') || offlineMapConfigured
  const tileProbeAvailable =
    featureAvailable(caps, 'routing_tiles') || featureAvailable(caps, 'system_layers_vector') || offlineMapAvailable

  // OSM data presence drives whether lift-import button is available
  const { data: osmStatus } = useQuery({
    queryKey: ['osm-status'],
    queryFn: fetchOSMStatus,
    enabled: osmImportEnabled,
  })
  const hasOsmData = osmStatus?.has_data ?? false

  const importLiftsMut = useMutation({ mutationFn: importLifts })

  // Local vector-tile server served through the authenticated API tile proxy.
  // The tile server's catalog endpoint lists every published tile source under `tiles`.
  const tileBase = getTileBaseUrl()
  const catalogUrl = `${tileBase}/catalog`
  const [tileStatus, setTileStatus] = useState<'loading' | 'ok' | 'unavailable'>('loading')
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

  // OSM region list + schedule (only meaningful when at least one region is imported)
  const { data: regionData } = useQuery({
    queryKey: ['osm-regions-status'],
    queryFn: fetchOSMRegionStatus,
    enabled: osmImportEnabled,
  })
  const importedRegions = regionData?.regions ?? []
  const hasImportedRegions = importedRegions.length > 0

  const [showImportModal, setShowImportModal] = useState(false)

  // OSMRegionManager pushes its "Alle Regionen aktualisieren" state up via useEffect
  // so we can render the button in the bottom action row alongside the other
  // OSM primary actions.
  const [batchUpdateProps, setBatchUpdateProps] = useState<OSMRegionManagerBatchUpdateProps | null>(null)

  const [schedInterval, setSchedInterval] = useState<string>('manual')
  const [schedWeekday, setSchedWeekday] = useState<number>(1)
  const [schedDay, setSchedDay] = useState<number>(1)
  const [schedHour, setSchedHour] = useState<number>(3)
  const [schedLoaded, setSchedLoaded] = useState(false)
  // The timing was set in the scheduled jobs view and has no exact form here.
  const [schedCustom, setSchedCustom] = useState(false)

  const { data: schedData } = useQuery<OSMSchedule>({
    queryKey: ['osm-schedule'],
    queryFn: getOSMSchedule,
    enabled: osmImportEnabled && hasImportedRegions,
  })

  useEffect(() => {
    if (schedData && !schedLoaded) {
      setSchedInterval(schedData.interval)
      setSchedWeekday(schedData.weekday)
      setSchedDay(schedData.day)
      setSchedHour(schedData.hour)
      setSchedCustom(schedData.custom === true)
      setSchedLoaded(true)
    }
  }, [schedData, schedLoaded])

  function computeNextUpdate(interval: string, weekday: number, day: number, hour: number): string {
    const now = new Date()
    const next = new Date()
    next.setMinutes(0, 0, 0)
    next.setHours(hour)
    if (interval === 'weekly') {
      const isoWeekday = now.getDay() === 0 ? 7 : now.getDay()
      let daysUntil = weekday - isoWeekday
      if (daysUntil < 0 || (daysUntil === 0 && now.getHours() >= hour)) {
        daysUntil += 7
      }
      next.setDate(now.getDate() + daysUntil)
    } else if (interval === 'monthly') {
      next.setDate(day)
      if (next <= now) {
        next.setMonth(next.getMonth() + 1)
      }
    }
    return next.toLocaleDateString(i18n.language, {
      weekday: 'long',
      day: 'numeric',
      month: 'long',
      hour: '2-digit',
      minute: '2-digit',
    })
  }

  function saveSchedule(schedule: OSMSchedule) {
    // Saving here replaces a timing from the scheduled jobs view.
    setSchedCustom(false)
    setOSMSchedule(schedule).catch(() => {
      addToast({ type: 'error', title: t('settings.adminMapTiles.scheduleSaveError'), duration: 0 })
    })
  }

  const tileBadgeStatus: CapBadgeStatus =
    tileStatus === 'loading' ? 'loading' : tileStatus === 'ok' ? 'active' : 'warning'
  const tileBadgeLabel =
    tileStatus === 'loading'
      ? t('settings.adminMapTiles.tileStatus.checking')
      : tileStatus === 'ok'
        ? t('settings.adminMapTiles.tileStatus.connected')
        : t('settings.adminMapTiles.tileStatus.unavailable')

  return (
    <div className="space-y-6">
      {/* 1. System map layer CRUD */}
      <MapLayersAdminSection />

      {/* 2. System overlay visibility */}
      <SystemLayerVisibilityAdminSection />

      {/* 3. Routing services */}
      <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-3">
        <div>
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t('settings.adminMapTiles.routing.title')}
          </h3>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
            {t('settings.adminMapTiles.routing.description')}
          </p>
        </div>
        <RoutingServicesPanel />
      </section>

      {/* 4. Geodata region manager + BRouter segment download */}
      <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-4">
        <div>
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {osmImportConfigured ? t('settings.adminMapTiles.osm.title') : t('settings.adminMapTiles.osm.brouterTitle')}
          </h3>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
            {osmImportConfigured
              ? t('settings.adminMapTiles.osm.description')
              : t('settings.adminMapTiles.osm.brouterDescription')}
          </p>
        </div>

        {/* OSM stats grid */}
        {osmImportConfigured && osmStatus && <OSMStatisticsPanel status={osmStatus} />}

        <OSMRegionManager
          hasOsmData={hasOsmData}
          fullGeodataAvailable={osmImportEnabled}
          onBatchUpdateState={osmImportEnabled ? setBatchUpdateProps : undefined}
        />
        {osmImportConfigured && !osmImportAvailable && (
          <p className="text-xs text-amber-600 dark:text-amber-400 leading-relaxed">
            {t('settings.adminMapTiles.osm.missingArtifacts')}
          </p>
        )}

        {/* OSM update scheduler — only meaningful with at least one imported region */}
        {osmImportEnabled && hasImportedRegions && (
          <div className="space-y-3 pt-3 border-t border-neutral-200 dark:border-neutral-700">
            <h4 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
              {t('settings.adminMapTiles.schedule.title')}
            </h4>
            <div className="flex flex-wrap gap-3 items-center text-sm">
              <div className="flex flex-col gap-1">
                <label className="text-xs text-neutral-500 dark:text-neutral-400">
                  {t('settings.adminMapTiles.schedule.interval')}
                </label>
                <select
                  value={schedInterval}
                  onChange={e => {
                    const v = e.target.value
                    setSchedInterval(v)
                    saveSchedule({ interval: v, weekday: schedWeekday, day: schedDay, hour: schedHour })
                  }}
                  className="rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                >
                  <option value="manual">{t('settings.adminMapTiles.schedule.options.manual')}</option>
                  <option value="weekly">{t('settings.adminMapTiles.schedule.options.weekly')}</option>
                  <option value="monthly">{t('settings.adminMapTiles.schedule.options.monthly')}</option>
                </select>
              </div>

              {schedInterval === 'weekly' && (
                <div className="flex flex-col gap-1">
                  <label className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('settings.adminMapTiles.schedule.weekday')}
                  </label>
                  <select
                    value={schedWeekday}
                    onChange={e => {
                      const v = Number(e.target.value)
                      setSchedWeekday(v)
                      saveSchedule({ interval: schedInterval, weekday: v, day: schedDay, hour: schedHour })
                    }}
                    className="rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                  >
                    <option value={1}>{t('settings.adminMapTiles.schedule.weekdays.monday')}</option>
                    <option value={2}>{t('settings.adminMapTiles.schedule.weekdays.tuesday')}</option>
                    <option value={3}>{t('settings.adminMapTiles.schedule.weekdays.wednesday')}</option>
                    <option value={4}>{t('settings.adminMapTiles.schedule.weekdays.thursday')}</option>
                    <option value={5}>{t('settings.adminMapTiles.schedule.weekdays.friday')}</option>
                    <option value={6}>{t('settings.adminMapTiles.schedule.weekdays.saturday')}</option>
                    <option value={7}>{t('settings.adminMapTiles.schedule.weekdays.sunday')}</option>
                  </select>
                </div>
              )}

              {schedInterval === 'monthly' && (
                <div className="flex flex-col gap-1">
                  <label className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('settings.adminMapTiles.schedule.dayOfMonth')}
                  </label>
                  <select
                    value={schedDay}
                    onChange={e => {
                      const v = Number(e.target.value)
                      setSchedDay(v)
                      saveSchedule({ interval: schedInterval, weekday: schedWeekday, day: v, hour: schedHour })
                    }}
                    className="rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                  >
                    {Array.from({ length: 28 }, (_, i) => (
                      <option key={i + 1} value={i + 1}>
                        {i + 1}.
                      </option>
                    ))}
                  </select>
                </div>
              )}

              {schedInterval !== 'manual' && (
                <div className="flex flex-col gap-1">
                  <label className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('settings.adminMapTiles.schedule.time')}
                  </label>
                  <select
                    value={schedHour}
                    onChange={e => {
                      const v = Number(e.target.value)
                      setSchedHour(v)
                      saveSchedule({ interval: schedInterval, weekday: schedWeekday, day: schedDay, hour: v })
                    }}
                    className="rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                  >
                    {Array.from({ length: 24 }, (_, i) => (
                      <option key={i} value={i}>
                        {String(i).padStart(2, '0')}:00
                      </option>
                    ))}
                  </select>
                </div>
              )}
            </div>
            {schedCustom && (
              <p className="text-sm text-amber-700 dark:text-amber-400">
                {t('settings.adminMapTiles.schedule.customHint')}
              </p>
            )}
            {schedInterval !== 'manual' && !schedCustom && (
              <p className="text-sm text-neutral-500">
                {t('settings.adminMapTiles.schedule.nextUpdate', {
                  date: computeNextUpdate(schedInterval, schedWeekday, schedDay, schedHour),
                })}
              </p>
            )}
            {schedInterval !== 'manual' && (
              <p className="text-xs text-neutral-500 dark:text-neutral-400">
                {t('settings.adminMapTiles.schedule.runsHint')}
              </p>
            )}
          </div>
        )}

        {/* Bottom-anchored primary-action row — all OSM data-modifying actions live here */}
        {osmImportEnabled && (
          <>
            <div className="space-y-2 pt-3 border-t border-neutral-200 dark:border-neutral-700">
              <button
                type="button"
                onClick={() => setShowImportModal(true)}
                className="w-full px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 cursor-pointer transition-colors"
              >
                {t('settings.adminMapTiles.osm.importAssistant')}
              </button>
              {batchUpdateProps?.visible && (
                <button
                  type="button"
                  onClick={batchUpdateProps.onClick}
                  disabled={batchUpdateProps.disabled}
                  className="w-full px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                >
                  {batchUpdateProps.label}
                </button>
              )}
              {segmentLiftImportAvailable && (
                <button
                  type="button"
                  onClick={() => importLiftsMut.mutate()}
                  disabled={importLiftsMut.isPending || !hasOsmData}
                  className="w-full px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                >
                  {importLiftsMut.isPending
                    ? t('settings.adminMapTiles.osm.importing')
                    : t('settings.adminMapTiles.osm.importLiftSegments')}
                </button>
              )}
            </div>
            {importLiftsMut.isSuccess && (
              <p className="text-xs text-emerald-600 dark:text-emerald-400">
                {t('settings.adminMapTiles.osm.importedLiftSegments', { count: importLiftsMut.data.imported })}
              </p>
            )}
          </>
        )}
      </section>

      {/* 5. DEM height data — narrative content first, primary action anchored at bottom of DEMSettings */}
      {demConfigured && (
        <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-3">
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t('settings.adminMapTiles.dem.title')}
          </h3>
          <ElevationDetailsPanel />
        </section>
      )}

      {/* 6. Offline map: combined card with tile-server status and PMTiles basemap */}
      {(offlineMapConfigured || tileProbeConfigured) && (
        <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-5">
          <div>
            <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t('settings.adminMapTiles.offline.title')}
            </h3>
            <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
              {t('settings.adminMapTiles.offline.description')}
            </p>
          </div>

          {/* Sub-block A: local vector-tile server (status fetched from its tile catalog) */}
          <div className="space-y-3">
            <div className="flex items-center justify-between gap-3 flex-wrap">
              <h4 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
                {t('settings.adminMapTiles.offline.tileServer')}
              </h4>
              <div className="flex items-center gap-3 flex-wrap">
                <CapBadge status={tileBadgeStatus} label={tileBadgeLabel} />
                {tileProbeAvailable && tileStatus !== 'loading' && (
                  <button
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

          {/* Sub-block B: PMTiles offline basemap */}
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
      )}

      {osmImportEnabled && showImportModal && <OSMImportModal onClose={() => setShowImportModal(false)} />}
    </div>
  )
}
