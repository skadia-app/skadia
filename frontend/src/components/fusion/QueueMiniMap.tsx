import { memo, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { RecordingPreview } from '@/api/recordingGroups'
import { getSourceColor } from '@/lib/comparisonColors'
import { lngToWorldX, latToWorldY } from '@/lib/webMercator'

function lines(track: string): GeoJSON.Position[][] {
  try {
    const geometry: GeoJSON.Geometry = JSON.parse(track)
    const parts =
      geometry.type === 'LineString'
        ? [geometry.coordinates]
        : geometry.type === 'MultiLineString'
          ? geometry.coordinates
          : []
    return parts.filter(
      line =>
        Array.isArray(line) &&
        line.length >= 2 &&
        line.every(p => Array.isArray(p) && Number.isFinite(p[0]) && Number.isFinite(p[1]) && Math.abs(p[1]) < 90),
    )
  } catch {
    return []
  }
}

// Project all recordings into the same local coordinates. Subtract the
// origin before handing them to SVG so even short tracks keep their detail.
function tracks(recordings: RecordingPreview[]) {
  let west = Infinity,
    north = Infinity,
    east = -Infinity,
    south = -Infinity
  let origin: GeoJSON.Position | undefined
  const paths = recordings.map(({ track_geojson }) => {
    if (!track_geojson) return ''
    return lines(track_geojson)
      .map(line =>
        line
          .map(([lng, lat], index) => {
            origin ??= [lng, latToWorldY(lat, 18)]
            const delta = lng - origin[0]
            const x = lngToWorldX(delta - 360 * Math.round(delta / 360), 18) - lngToWorldX(0, 18)
            const y = latToWorldY(lat, 18) - origin[1]
            west = Math.min(west, x)
            east = Math.max(east, x)
            north = Math.min(north, y)
            south = Math.max(south, y)
            return `${index ? 'L' : 'M'}${x.toFixed(2)} ${y.toFixed(2)}`
          })
          .join(''),
      )
      .join('')
  })
  if (!origin) return null
  const padding = Math.max(east - west, south - north, 1) * 0.045
  return {
    paths,
    viewBox: `${west - padding} ${north - padding} ${east - west + 2 * padding} ${south - north + 2 * padding}`,
  }
}

export default memo(function QueueMiniMap({ recordings }: { recordings: RecordingPreview[] }) {
  const { t } = useTranslation()
  const map = useMemo(() => tracks(recordings), [recordings])
  if (!map) return null
  return (
    <svg
      role="img"
      aria-label={t('recordingCards.tracks', { count: map.paths.filter(Boolean).length })}
      viewBox={map.viewBox}
      className="block h-40 w-full rounded-lg bg-neutral-100 dark:bg-neutral-800"
      fill="none"
      strokeWidth={2.25}
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      {/* Paint the first recordings last so the primary stays visible on shared sections. */}
      {map.paths
        .map(
          (path, index) =>
            path && (
              <path
                key={recordings[index].id}
                d={path}
                vectorEffect="non-scaling-stroke"
                stroke={getSourceColor(index)}
              />
            ),
        )
        .reverse()}
    </svg>
  )
})
