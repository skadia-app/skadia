// Lightweight static track preview: draws raster tiles from the active base
// layer when it is a raster source, or a neutral tile-free background for
// vector/offline base layers so no external requests are made.

import { useMemo } from 'react'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { layerArea, tilesInArea } from '@/lib/mapLayerArea'
import { layerTileSize, layerTileTemplate } from '@/lib/mapLayerSource'
import { isAuthenticatedTilePath } from '@/lib/mapRequestTransform'
import { fillTileTemplate, lowestTileZoom, TILE_SIZE as TILE_PX } from '@/lib/tileTemplate'
import { cn } from '@/lib/utils'
import { latToWorldY, lngToWorldX } from '@/lib/webMercator'

function attributionToPlainText(html: string): string {
  let out = ''
  let depth = 0
  for (let i = 0; i < html.length; i++) {
    const ch = html[i]
    if (ch === '<') {
      depth++
    } else if (ch === '>') {
      if (depth > 0) depth--
    } else if (depth === 0) {
      out += ch
    }
  }
  return out
    .replace(/&copy;/gi, '©')
    .replace(/&amp;/gi, '&')
    .replace(/\s+/g, ' ')
    .trim()
}

interface Props {
  geojsonStr: string
  color: string
  className?: string
  /** Draws only the track, for small pictures and long lists: no tiles are requested. */
  trackOnly?: boolean
}

interface TileData {
  z: number
  tx: number
  ty: number
  /** Position in SVG/world pixel space */
  x: number
  y: number
}

/** Largest zoom the preview draws at. */
const MAX_VIEW_ZOOM = 17

interface MapData {
  viewBox: string
  vbLeft: number
  vbTop: number
  tiles: TileData[]
  /** Edge length of a drawn tile; larger than the image when it is enlarged. */
  tileSize: number
  trackPoints: string
  VW: number
  VH: number
}

/**
 * Renders a GeoJSON LineString as a track overlay without MapLibre.
 *
 * Follows the active base layer resolved by `useBaseMapStyle`:
 * - Raster base layers render their tiles as SVG `<image>` nodes.
 * - Vector base layers (offline or external vector styles) and loading states
 *   render the track on a neutral background with no tile requests.
 */
export default function StaticTrackMap({ geojsonStr, color, className, trackOnly = false }: Props) {
  const { layer } = useBaseMapStyle()
  const rasterTemplate = useMemo(() => {
    const template = !trackOnly && layer?.source_kind === 'raster_tiles' ? layerTileTemplate(layer) : undefined
    if (!template) return null
    const sampleUrl = fillTileTemplate(template, { z: 0, x: 0, y: 0 }, TILE_PX)
    if (sampleUrl === null || !URL.canParse(sampleUrl, window.location.href)) return null
    // SVG <image> elements cannot attach Authorization headers, so tiles of the
    // Skadia server are left out for a neutral background.
    return isAuthenticatedTilePath(sampleUrl) ? null : template
  }, [layer, trackOnly])

  const attributionText = useMemo(() => {
    if (!rasterTemplate || !layer?.attribution) return ''
    return attributionToPlainText(layer.attribution)
  }, [rasterTemplate, layer?.attribution])

  // Outside its zoom range and area the layer has no tiles: a large track gets
  // the neutral background, a small one the enlarged tiles of the largest zoom,
  // as on the interactive maps.
  const minZoom = lowestTileZoom(rasterTemplate ?? '', layer?.min_zoom)
  const maxZoom = layer?.max_zoom ?? MAX_VIEW_ZOOM
  const imageSize = layer ? layerTileSize(layer) : TILE_PX
  const area = useMemo(() => layer && layerArea(layer), [layer])

  const data = useMemo<MapData | null>(() => {
    let coords: [number, number][]
    try {
      const geo = JSON.parse(geojsonStr) as { type: string; coordinates: [number, number][] }
      if (geo.type !== 'LineString' || !geo.coordinates?.length) return null
      coords = geo.coordinates
    } catch {
      return null
    }
    if (coords.length < 2) return null

    let minLng = Infinity
    let maxLng = -Infinity
    let minLat = Infinity
    let maxLat = -Infinity
    for (const [lng, lat] of coords) {
      if (lng < minLng) minLng = lng
      if (lng > maxLng) maxLng = lng
      if (lat < minLat) minLat = lat
      if (lat > maxLat) maxLat = lat
    }

    let VW = 500
    let VH = 300

    let zoom = 5
    for (let z = MAX_VIEW_ZOOM; z >= 1; z--) {
      const xSpan = lngToWorldX(maxLng, z) - lngToWorldX(minLng, z)
      const ySpan = latToWorldY(minLat, z) - latToWorldY(maxLat, z)
      if (xSpan <= VW * 0.72 && ySpan <= VH * 0.72) {
        zoom = z
        break
      }
    }

    const trackCenterX = (lngToWorldX(minLng, zoom) + lngToWorldX(maxLng, zoom)) / 2
    const trackCenterY = (latToWorldY(minLat, zoom) + latToWorldY(maxLat, zoom)) / 2

    if (trackOnly) {
      // Without tiles the picture need not follow a zoom level: fit the track.
      const width = lngToWorldX(maxLng, zoom) - lngToWorldX(minLng, zoom)
      const height = latToWorldY(minLat, zoom) - latToWorldY(maxLat, zoom)
      VW = Math.max(width, (height * VW) / VH, 1) / 0.76
      VH = VW * 0.6
    }

    const vbLeft = trackCenterX - VW / 2
    const vbTop = trackCenterY - VH / 2
    const viewBox = `${vbLeft.toFixed(trackOnly ? 2 : 0)} ${vbTop.toFixed(trackOnly ? 2 : 0)} ${VW} ${VH}`

    // A larger image shows the area of several tiles of the grid the preview is
    // laid out in, so it is taken from a lower zoom.
    const tileZoom = Math.min(zoom - Math.log2(imageSize / TILE_PX), maxZoom)
    const tileSize = TILE_PX * 2 ** (zoom - tileZoom)
    const available = tilesInArea(area, tileZoom)
    const leftTile = Math.max(available.left, Math.floor(vbLeft / tileSize))
    const rightTile = Math.min(available.right, Math.floor((vbLeft + VW) / tileSize))
    const topTile = Math.max(available.top, Math.floor(vbTop / tileSize))
    const bottomTile = Math.min(available.bottom, Math.floor((vbTop + VH) / tileSize))

    const tiles: TileData[] = []
    for (let ty = topTile; tileZoom >= minZoom && ty <= bottomTile; ty++) {
      for (let tx = leftTile; tx <= rightTile; tx++) {
        tiles.push({ z: tileZoom, tx, ty, x: tx * tileSize, y: ty * tileSize })
      }
    }

    const trackPoints = coords
      .map(([lng, lat]) => `${lngToWorldX(lng, zoom).toFixed(1)},${latToWorldY(lat, zoom).toFixed(1)}`)
      .join(' ')

    return {
      viewBox,
      vbLeft,
      vbTop,
      tiles,
      tileSize,
      trackPoints,
      VW,
      VH,
    }
  }, [geojsonStr, minZoom, maxZoom, imageSize, area, trackOnly])

  if (!data) return null
  const { viewBox, vbLeft, vbTop, tiles, tileSize, trackPoints, VW, VH } = data

  return (
    <div>
      <div className={cn('overflow-hidden bg-neutral-100 dark:bg-neutral-800', className)}>
        <svg viewBox={viewBox} className="w-full h-full block" aria-hidden="true">
          {rasterTemplate && tiles.length > 0 ? (
            <>
              {tiles.map(t => (
                <image
                  key={`${t.tx}-${t.ty}`}
                  href={fillTileTemplate(rasterTemplate, { z: t.z, x: t.tx, y: t.ty }, imageSize) ?? undefined}
                  x={t.x}
                  y={t.y}
                  width={tileSize}
                  height={tileSize}
                  preserveAspectRatio="none"
                />
              ))}
              <rect x={vbLeft} y={vbTop} width={VW} height={VH} fill="rgba(0,0,0,0.18)" />
            </>
          ) : null}

          <polyline
            points={trackPoints}
            fill="none"
            stroke={color}
            strokeWidth={trackOnly ? VW * 0.05 : 8}
            strokeLinecap="round"
            strokeLinejoin="round"
            opacity={trackOnly ? 0.18 : 0.35}
          />

          <polyline
            points={trackPoints}
            fill="none"
            stroke={color}
            strokeWidth={trackOnly ? VW * 0.02 : 3.5}
            strokeLinecap="round"
            strokeLinejoin="round"
            opacity="0.95"
          />
        </svg>
      </div>
      {/* Below the drawing: in it, text does not wrap, and on top of a small
          preview a long attribution would hide the track. */}
      {attributionText && tiles.length > 0 ? (
        <p className="mt-1 text-[9px] leading-tight break-words text-neutral-500 dark:text-neutral-400">
          {attributionText}
        </p>
      ) : null}
    </div>
  )
}
