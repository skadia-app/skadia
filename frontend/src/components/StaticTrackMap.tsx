// Lightweight static track preview: draws raster tiles from the active base
// layer when it is a raster source, or a neutral tile-free background for
// vector/offline base layers so no external requests are made.

import { useMemo } from 'react'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { expandSwitch } from '@/lib/mapStyles'
import { cn } from '@/lib/utils'

const TILE_PX = 256

/** Longitude -> world pixel X at zoom z */
function lngToWorldX(lng: number, z: number): number {
  return ((lng + 180) / 360) * TILE_PX * Math.pow(2, z)
}

/** Latitude -> world pixel Y at zoom z (Web Mercator) */
function latToWorldY(lat: number, z: number): number {
  const r = (lat * Math.PI) / 180
  return ((1 - Math.log(Math.tan(r) + 1 / Math.cos(r)) / Math.PI) / 2) * TILE_PX * Math.pow(2, z)
}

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

function resolveRasterTileUrl(templates: string[], z: number, tx: number, ty: number): string {
  const template = templates[Math.abs(tx + ty) % templates.length]
  return template.replace('{z}', String(z)).replace('{x}', String(tx)).replace('{y}', String(ty))
}

interface Props {
  geojsonStr: string
  color: string
  className?: string
}

interface TileData {
  z: number
  tx: number
  ty: number
  /** Position in SVG/world pixel space */
  x: number
  y: number
}

interface MapData {
  viewBox: string
  vbLeft: number
  vbTop: number
  tiles: TileData[]
  trackPoints: string
  attrX: number
  attrY: number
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
export default function StaticTrackMap({ geojsonStr, color, className }: Props) {
  const { layer } = useBaseMapStyle()
  const rasterTemplates = useMemo(() => {
    if (layer?.source_kind !== 'raster_tiles' || !layer.url_template) return null
    const expanded = expandSwitch(layer.url_template)
    // SVG <image> elements cannot attach Authorization headers, so skip
    // same-origin authenticated tile proxy templates and render a neutral canvas.
    try {
      const origin = typeof window !== 'undefined' ? window.location.origin : ''
      const parsed = new URL(expanded[0], origin || 'http://localhost')
      if (origin && parsed.origin === origin && parsed.pathname.startsWith('/api/v1/tiles/')) {
        return null
      }
    } catch {
      return null
    }
    return expanded
  }, [layer?.source_kind, layer?.url_template])

  const attributionText = useMemo(() => {
    if (!rasterTemplates || !layer?.attribution) return ''
    return attributionToPlainText(layer.attribution)
  }, [rasterTemplates, layer?.attribution])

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

    const VW = 500
    const VH = 300

    let zoom = 5
    for (let z = 17; z >= 1; z--) {
      const xSpan = lngToWorldX(maxLng, z) - lngToWorldX(minLng, z)
      const ySpan = latToWorldY(minLat, z) - latToWorldY(maxLat, z)
      if (xSpan <= VW * 0.72 && ySpan <= VH * 0.72) {
        zoom = z
        break
      }
    }

    const trackCenterX = (lngToWorldX(minLng, zoom) + lngToWorldX(maxLng, zoom)) / 2
    const trackCenterY = (latToWorldY(minLat, zoom) + latToWorldY(maxLat, zoom)) / 2

    const vbLeft = trackCenterX - VW / 2
    const vbTop = trackCenterY - VH / 2
    const viewBox = `${vbLeft.toFixed(0)} ${vbTop.toFixed(0)} ${VW} ${VH}`

    const maxTile = Math.pow(2, zoom) - 1
    const leftTile = Math.max(0, Math.floor(vbLeft / TILE_PX))
    const rightTile = Math.min(maxTile, Math.floor((vbLeft + VW) / TILE_PX))
    const topTile = Math.max(0, Math.floor(vbTop / TILE_PX))
    const bottomTile = Math.min(maxTile, Math.floor((vbTop + VH) / TILE_PX))

    const tiles: TileData[] = []
    for (let ty = topTile; ty <= bottomTile; ty++) {
      for (let tx = leftTile; tx <= rightTile; tx++) {
        tiles.push({ z: zoom, tx, ty, x: tx * TILE_PX, y: ty * TILE_PX })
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
      trackPoints,
      attrX: vbLeft + VW - 3,
      attrY: vbTop + VH - 4,
      VW,
      VH,
    }
  }, [geojsonStr])

  if (!data) return null
  const { viewBox, vbLeft, vbTop, tiles, trackPoints, attrX, attrY, VW, VH } = data

  return (
    <div className={cn('overflow-hidden bg-neutral-100 dark:bg-neutral-800', className)}>
      <svg viewBox={viewBox} className="w-full h-full block" aria-hidden="true">
        {rasterTemplates ? (
          <>
            {tiles.map(t => (
              <image
                key={`${t.tx}-${t.ty}`}
                href={resolveRasterTileUrl(rasterTemplates, t.z, t.tx, t.ty)}
                x={t.x}
                y={t.y}
                width={TILE_PX}
                height={TILE_PX}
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
          strokeWidth="8"
          strokeLinecap="round"
          strokeLinejoin="round"
          opacity="0.35"
        />

        <polyline
          points={trackPoints}
          fill="none"
          stroke={color}
          strokeWidth="3.5"
          strokeLinecap="round"
          strokeLinejoin="round"
          opacity="0.95"
        />

        {attributionText ? (
          <text
            x={attrX}
            y={attrY}
            textAnchor="end"
            fontSize="9"
            fill="rgba(255,255,255,0.85)"
            stroke="rgba(0,0,0,0.6)"
            strokeWidth="2.5"
            paintOrder="stroke"
            style={{ fontFamily: 'sans-serif' }}
          >
            {attributionText}
          </text>
        ) : null}
      </svg>
    </div>
  )
}
