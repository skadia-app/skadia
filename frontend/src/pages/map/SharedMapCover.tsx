import { useEffect, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchSharedMapSummary, sharedMapTileUrl } from '@/api/sharedMap'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { useHeatmapTiles } from '@/hooks/useHeatmapTiles'
import { fmtNumber } from '@/lib/format'
import { keepControlsAboveAttribution } from '@/lib/mapAttribution'
import { type MapFilterState, validMapDates } from '@/lib/mapFilterState'
import { addHeatmapLayers, heatmapFilterParams, removeHeatmapLayers } from '@/lib/mapHeatmap'
import { onPersistentCameraMoved } from '@/lib/mapCamera'
import type { BaseStyle } from '@/lib/mapStyles'
import * as gl from '@/lib/maplibre'
import { activityOpacityScale } from './activityLayers'
import { cameraOf, type Camera } from './compare/comparison'
import { MapLayerPicker } from './MapLayerPicker'
import { useMapLayout } from './useMapLayout'
import { useMapSurface } from './useMapSurface'
import { NOTICE_MS } from './useMapNotice'
import { focusLost, focusView, ViewModeMenu, ViewModePicker, type MapView } from './ViewModePicker'

/** Fainter lines would say that others see nothing. */
const MIN_OPACITY = 50

interface Props {
  camera: Camera
  userId: string
  catalog: UseBaseMapStyleResult
  setBaseStyle: (style: BaseStyle) => void
  filters: MapFilterState
  /** The filters of the map, to look at. */
  filterPanel: ReactNode
  /** The room that the filters take, as on the own map. */
  padding: CSSProperties
  /** The section shown, after each move. */
  onMoved: (camera: Camera) => void
  /** Leaves for a view of the own map, at the section shown last. */
  leave: (view: Exclude<MapView, 'shared'>, camera: Camera) => void
}

interface SurfaceState {
  loading: boolean
  /** The map, or a part of it, could not be loaded. */
  failed: boolean
}

/**
 * The own heatmap as others may see it: only shared trips, without the parts
 * in private zones. A map of its own, so nothing of the own map can show through.
 */
export function SharedMapCover({
  camera,
  userId,
  catalog,
  setBaseStyle,
  filters,
  filterPanel,
  padding,
  onMoved,
  leave,
}: Props) {
  const lastCamera = useRef(camera)
  const layout = useMapLayout()
  const menuRef = useRef<HTMLButtonElement>(null)
  const [surface, setSurface] = useState<SurfaceState>({ loading: true, failed: false })
  const { teleportThresholdM, waiting } = useHeatmapTiles(userId, true, filters)
  const params = heatmapFilterParams(filters, teleportThresholdM)
  // The server refuses a period that ends before it starts. No trip lies in it.
  const validPeriod = validMapDates(filters)
  // Zones and what is shared may have changed since the last look.
  const summary = useQuery({
    queryKey: ['shared-map-summary', userId, params.toString()],
    queryFn: () => fetchSharedMapSummary(params),
    enabled: !waiting && validPeriod,
    staleTime: Infinity,
    gcTime: 0,
  })
  const filtered = heatmapFilterParams(filters).size > 0
  const counted = validPeriod ? summary : { data: { total: 0, shared: 0 }, isError: false }
  const notice = useSharedNotice(counted, surface.failed || (!catalog.style && !catalog.isLoading), filtered)

  // The button that was pressed went away with the other map, or with a change of the width.
  const { viewModeGroupRef, viewModesCollapsed } = layout
  useEffect(() => {
    if (focusLost(viewModeGroupRef)) focusView(viewModeGroupRef, menuRef)
  }, [viewModeGroupRef, viewModesCollapsed])

  const select = (view: MapView) => {
    if (view !== 'shared') leave(view, lastCamera.current)
  }
  return (
    <div className="fixed inset-x-0 bottom-0 top-14 z-40 flex flex-col bg-white dark:bg-neutral-900">
      <div className="relative flex min-h-0 flex-1 overflow-hidden" style={padding}>
        <div ref={layout.mapRelativeRef} data-map-area className="relative min-h-0 flex-1 overflow-hidden">
          {catalog.style && catalog.styleKey && (
            <Surface
              key={catalog.styleKey}
              style={catalog.style}
              camera={lastCamera}
              tileUrl={waiting || !validPeriod ? null : sharedMapTileUrl(params)}
              filters={filters}
              onMoved={onMoved}
              report={setSurface}
            />
          )}
          <MapLayerPicker
            catalog={catalog}
            setBaseStyle={setBaseStyle}
            baseStylesCollapsed={layout.baseStylesCollapsed}
            baseStylesFullRowRef={layout.baseStylesFullRowRef}
            collapsedRowRef={layout.collapsedRowRef}
          >
            {viewModesCollapsed && <ViewModeMenu view="shared" onSelect={select} buttonRef={menuRef} />}
          </MapLayerPicker>
          <ViewModePicker
            viewModeGroupRef={viewModeGroupRef}
            collapsed={viewModesCollapsed}
            view="shared"
            onSelect={select}
            isMapTilesLoading={surface.loading || waiting}
            notice={notice}
          />
        </div>
        {filterPanel}
      </div>
    </div>
  )
}

function useSharedNotice(
  { data, isError }: { data?: { total: number; shared: number }; isError: boolean },
  failed: boolean,
  filtered: boolean,
): string | null {
  const { t } = useTranslation()
  const [over, setOver] = useState(false)
  // Only the good case goes away: an empty map must not look like an error, nor an error like an empty map.
  const passing = !failed && !isError && !!data?.shared
  useEffect(() => {
    setOver(false)
    if (!passing) return
    const timer = setTimeout(() => setOver(true), NOTICE_MS)
    return () => clearTimeout(timer)
  }, [passing])

  if (isError) return t('map.sharedView.failed')
  if (failed) return t('map.sharedView.incomplete')
  if (!data) return t('map.sharedView.title')
  if (!data.total) return t(filtered ? 'map.sharedView.filteredOut' : 'map.sharedView.noTrips')
  if (passing && over) return null
  return t('map.sharedView.count', {
    count: data.total,
    shared: fmtNumber(data.shared, 0),
    total: fmtNumber(data.total, 0),
  })
}

interface SurfaceProps {
  style: NonNullable<UseBaseMapStyleResult['style']>
  camera: React.RefObject<Camera>
  tileUrl: string | null
  filters: MapFilterState
  onMoved: (camera: Camera) => void
  report: (state: SurfaceState) => void
}

function Surface({ style, camera, tileUrl, filters, onMoved, report }: SurfaceProps) {
  const container = useRef<HTMLDivElement>(null)
  const { mapRef, version, failed, incomplete, loading } = useMapSurface({
    container,
    style,
    camera: () => camera.current,
    interactive: true,
    attach: map => {
      map.addControl(new gl.NavigationControl(), 'top-left')
      map.addControl(new gl.AttributionControl({ compact: true }), 'bottom-right')
      const release = keepControlsAboveAttribution(container.current!)
      map.on('move', () => {
        camera.current = cameraOf(map)
      })
      const endMoves = onPersistentCameraMoved(map, () => onMoved(camera.current))
      const observer = new ResizeObserver(() => map.resize())
      observer.observe(container.current!)
      return () => {
        observer.disconnect()
        endMoves()
        release()
      }
    },
  })

  useEffect(() => {
    const map = mapRef.current
    if (!map || !version || !tileUrl) return
    removeHeatmapLayers(map)
    addHeatmapLayers(
      map,
      tileUrl,
      filters.heatmapColor,
      undefined,
      activityOpacityScale(Math.max(filters.opacity, MIN_OPACITY)),
    )
  }, [mapRef, version, tileUrl, filters.heatmapColor, filters.opacity])

  useEffect(() => {
    report({ loading: !failed && (loading || !version), failed: failed || incomplete })
  }, [report, loading, version, failed, incomplete])

  return <div ref={container} className="h-full w-full" />
}
