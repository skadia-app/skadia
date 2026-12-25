import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getDEMRegionStatus, type DEMStatusResponse } from '@/api/osm'
import { fmtNumber } from '@/lib/format'

/** Query key of the elevation status per region. */
export const DEM_REGION_STATUS_KEY = ['dem-region-status'] as const

/**
 * Elevation data status: cells present per region, the raster sources and
 * the import guide for high-resolution data. Elevation data of an area is
 * downloaded through its "Höhendaten" feature in the Daten tab.
 */
export function DEMSettings() {
  const { t } = useTranslation()

  const { data } = useQuery<DEMStatusResponse>({
    queryKey: DEM_REGION_STATUS_KEY,
    queryFn: getDEMRegionStatus,
  })

  const sources = data?.sources ?? []

  const regions = data?.regions ?? []
  const hasImportedRegions = regions.length > 0
  const hgtPresent = regions.reduce((s, r) => s + r.tiles_present, 0)
  const allComplete = regions.every(r => r.complete)

  return (
    <div className="space-y-3">
      {/* Per-region DEM coverage */}
      {hasImportedRegions ? (
        <div className="space-y-2">
          <p className="text-sm text-neutral-700 dark:text-neutral-300">
            <span className="font-medium">{fmtNumber(hgtPresent)}</span> {t('map.dem.hgtTiles')}
            <span className="text-neutral-400 ml-1">(GLO-30, 30m)</span>
          </p>
          <div className="flex flex-wrap gap-2">
            {regions.map(r => {
              // tiles_needed = -1 means no manifest yet (unknown completeness)
              const hasManifest = r.tiles_needed >= 0
              const statusColor = !hasManifest
                ? r.tiles_present > 0
                  ? 'bg-neutral-500/10 text-neutral-600 dark:text-neutral-400'
                  : 'bg-red-500/10 text-red-600 dark:text-red-400'
                : r.complete
                  ? 'bg-green-500/10 text-green-600 dark:text-green-400'
                  : 'bg-red-500/10 text-red-600 dark:text-red-400'
              const dotColor = !hasManifest
                ? r.tiles_present > 0
                  ? 'bg-neutral-400'
                  : 'bg-red-500'
                : r.complete
                  ? 'bg-green-500'
                  : 'bg-red-500'

              return (
                <span
                  key={r.id}
                  className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-xs font-medium ${statusColor}`}
                >
                  <span className={`h-1.5 w-1.5 rounded-full ${dotColor}`} />
                  {r.label}
                  {hasManifest ? (
                    <span className="opacity-60">
                      ({r.tiles_present}/{r.tiles_needed})
                    </span>
                  ) : r.tiles_present > 0 ? (
                    <span className="opacity-60">({r.tiles_present})</span>
                  ) : null}
                </span>
              )
            })}
          </div>
          {!allComplete && (
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              {regions.some(r => r.tiles_needed < 0) ? t('map.dem.statusUnknown') : t('map.dem.incomplete')}
            </p>
          )}
        </div>
      ) : (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('map.dem.noImportedRegions')}</p>
      )}

      {/* DB raster tiles — secondary info in collapsible */}
      {sources.length > 0 && (
        <details className="text-xs">
          <summary className="cursor-pointer text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100">
            {t('map.dem.sourcesSummary', { count: fmtNumber(data?.total_tiles ?? 0) })}
          </summary>
          <div className="mt-2 overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="border-b text-neutral-500 dark:text-neutral-400 text-xs">
                  <th className="text-left pb-2 pr-4">{t('map.dem.source')}</th>
                  <th className="text-left pb-2 pr-4">{t('map.dem.resolution')}</th>
                  <th className="text-left pb-2">{t('map.dem.tiles')}</th>
                </tr>
              </thead>
              <tbody>
                {sources.map(s => (
                  <tr key={s.source} className="border-b last:border-0">
                    <td className="py-2 pr-4 font-medium">{s.source}</td>
                    <td className="py-2 pr-4 text-neutral-500 dark:text-neutral-400">{s.resolution_m}m</td>
                    <td className="py-2 text-neutral-500 dark:text-neutral-400">{fmtNumber(s.tile_count)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </details>
      )}

      <details className="text-xs">
        <summary className="cursor-pointer text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100">
          {t('map.dem.importGuide')}
        </summary>
        <div className="mt-2 space-y-3 pl-2 border-l-2 border-neutral-200 dark:border-neutral-800">
          <div>
            <p className="font-medium">{t('map.dem.eea10Title')}</p>
            <p className="text-neutral-500 dark:text-neutral-400">
              {t('map.dem.requestAccess')}: dataspace.copernicus.eu
            </p>
            <code className="block bg-neutral-100 dark:bg-neutral-800 px-2 py-1 rounded mt-1">
              ./scripts/dem-import.sh eea10 ./data/dem/eea10/ 10
            </code>
          </div>
          <div>
            <p className="font-medium">{t('map.dem.lidarAtTitle')}</p>
            <p className="text-neutral-500 dark:text-neutral-400">data.bev.gv.at ({t('map.dem.free')})</p>
            <code className="block bg-neutral-100 dark:bg-neutral-800 px-2 py-1 rounded mt-1">
              ./scripts/dem-import.sh lidar_at ./data/dem/lidar_at/ 1
            </code>
          </div>
          <div>
            <p className="font-medium">{t('map.dem.sonnyTitle')}</p>
            <p className="text-neutral-500 dark:text-neutral-400">
              <a
                href="https://sonny.4lima.de"
                target="_blank"
                rel="noopener noreferrer"
                className="text-accent-DEFAULT hover:underline"
              >
                sonny.4lima.de
              </a>{' '}
              — {t('map.dem.sonnyDescription')}
            </p>
          </div>
          <div>
            <p className="font-medium">{t('map.dem.glo30Title')}</p>
            <p className="text-neutral-500 dark:text-neutral-400">{t('map.dem.glo30Description')}</p>
            <code className="block bg-neutral-100 dark:bg-neutral-800 px-2 py-1 rounded mt-1">
              ./scripts/dem-import.sh copernicus30 ./data/dem/copernicus30/ 30
            </code>
          </div>
          <p className="text-neutral-500 dark:text-neutral-400 mt-2">{t('map.dem.benefit')}</p>
        </div>
      </details>
    </div>
  )
}
