import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useRef, useEffect } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { METERS_PER_MILE, roundRuleNumber } from './units'
import { distanceToDisplayValue, distanceInputUnit, distanceFromDisplayValue } from '@/lib/units'
import { inputClass } from './catalog'
import ZoneEditor, { type ZoneData } from '@/components/ZoneEditor'
import 'maplibre-gl/dist/maplibre-gl.css'

// ---------------------------------------------------------------------------
// Unified Geofence components
// ---------------------------------------------------------------------------

export interface UnifiedGeofenceValue {
  check: 'start' | 'end' | 'track'
  mode: 'inside' | 'outside'
  shape: 'circle' | 'polygon'
  lat?: number
  lon?: number
  radius_m?: number
  polygon?: string
}

// CircleGeofenceInner — pin + radius map (extracted from old GeofenceEditor)
function CircleGeofenceInner({
  lat,
  lon,
  radiusM,
  onChange,
}: {
  lat: number
  lon: number
  radiusM: number
  onChange: (lat: number, lon: number, radiusM: number) => void
}) {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()
  const containerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const markerRef = useRef<maplibregl.Marker | null>(null)
  const circleSourceId = 'gfc-circle'
  const stateRef = useRef({ lat, lon, radiusM })
  stateRef.current = { lat, lon, radiusM }

  function buildCircleGeoJSON(clat: number, clon: number, r: number) {
    const points = 64
    const coords: [number, number][] = []
    const earthRadius = 6371000
    const angularDist = r / earthRadius
    const latRad = (clat * Math.PI) / 180
    const lonRad = (clon * Math.PI) / 180
    for (let i = 0; i <= points; i++) {
      const bearing = ((i * 360) / points) * (Math.PI / 180)
      const pLat = Math.asin(
        Math.sin(latRad) * Math.cos(angularDist) + Math.cos(latRad) * Math.sin(angularDist) * Math.cos(bearing),
      )
      const pLon =
        lonRad +
        Math.atan2(
          Math.sin(bearing) * Math.sin(angularDist) * Math.cos(latRad),
          Math.cos(angularDist) - Math.sin(latRad) * Math.sin(pLat),
        )
      coords.push([(pLon * 180) / Math.PI, (pLat * 180) / Math.PI])
    }
    return {
      type: 'Feature' as const,
      geometry: { type: 'Polygon' as const, coordinates: [coords] },
      properties: {},
    }
  }

  function updateCircle(map: maplibregl.Map, clat: number, clon: number, r: number) {
    const src = map.getSource(circleSourceId) as maplibregl.GeoJSONSource | undefined
    if (src) src.setData(buildCircleGeoJSON(clat, clon, r) as any)
  }

  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  useEffect(() => {
    const initStyle = resolvedStyleRef.current
    if (!containerRef.current || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current
    const map = new maplibregl.Map({
      container: containerRef.current,
      style: initStyle,
      center: [lon || 10.0, lat || 51.0],
      zoom: lat ? 11 : 5,
      transformRequest: mapRequestTransform,
    })
    mapRef.current = map

    let controlsBound = false
    const addCircleOverlays = () => {
      const s = stateRef.current
      if (!map.getSource(circleSourceId)) {
        map.addSource(circleSourceId, {
          type: 'geojson',
          data: buildCircleGeoJSON(s.lat || 51, s.lon || 10, s.radiusM || 1000) as any,
        })
      }
      if (!map.getLayer('gfc-fill')) {
        map.addLayer({
          id: 'gfc-fill',
          type: 'fill',
          source: circleSourceId,
          paint: { 'fill-color': '#f97316', 'fill-opacity': 0.2 },
        })
      }
      if (!map.getLayer('gfc-outline')) {
        map.addLayer({
          id: 'gfc-outline',
          type: 'line',
          source: circleSourceId,
          paint: { 'line-color': '#f97316', 'line-width': 2 },
        })
      }

      if (!controlsBound) {
        controlsBound = true
        const marker = new maplibregl.Marker({ color: '#f97316', draggable: true })
          .setLngLat([s.lon || 10.0, s.lat || 51.0])
          .addTo(map)
        markerRef.current = marker

        marker.on('dragend', () => {
          const lngLat = marker.getLngLat()
          const cur = stateRef.current
          updateCircle(map, lngLat.lat, lngLat.lng, cur.radiusM || 1000)
          onChange(lngLat.lat, lngLat.lng, cur.radiusM || 1000)
        })

        map.on('click', e => {
          const { lat: clat, lng: clng } = e.lngLat
          marker.setLngLat([clng, clat])
          const cur = stateRef.current
          updateCircle(map, clat, clng, cur.radiusM || 1000)
          onChange(clat, clng, cur.radiusM || 1000)
        })
      }
    }

    map.on('style.load', addCircleOverlays)
    map.on('load', addCircleOverlays)

    return () => {
      map.remove()
      mapRef.current = null
      markerRef.current = null
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasStyle])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !map.isStyleLoaded()) return
    updateCircle(map, lat || 51, lon || 10, radiusM || 1000)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [radiusM])

  const radiusDisplay = unitFormatters.formatDistanceCompact(radiusM)
  const radiusInputValue = roundRuleNumber(distanceToDisplayValue(radiusM, unitFormatters.options.units))
  const radiusInputStep = unitFormatters.options.units === 'imperial' ? roundRuleNumber(50 / METERS_PER_MILE) : 0.05
  const radiusInputUnit = distanceInputUnit(unitFormatters.options.units)

  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2 flex-wrap">
        <div className="flex items-center gap-2 flex-1 min-w-[260px]">
          <label className="text-xs text-neutral-600 dark:text-neutral-400 whitespace-nowrap">
            {t('ruleEditor.geofence.radius')}{' '}
            <span className="font-medium text-neutral-900 dark:text-neutral-100">{radiusDisplay}</span>
          </label>
          <input
            type="range"
            min={50}
            max={200000}
            step={50}
            value={radiusM}
            onChange={e => onChange(lat, lon, Number(e.target.value))}
            className="flex-1 accent-accent-DEFAULT"
          />
          <input
            type="number"
            min={radiusInputStep}
            step={radiusInputStep}
            value={radiusInputValue}
            onChange={e => {
              const fallback = distanceToDisplayValue(1000, unitFormatters.options.units)
              const rawValue = Number(e.target.value) || fallback
              const v = Math.max(50, Math.round(distanceFromDisplayValue(rawValue, unitFormatters.options.units)))
              onChange(lat, lon, v)
            }}
            className={inputClass + ' w-24 py-1 text-xs'}
            title={t('ruleEditor.geofence.radius')}
          />
          <span className="text-xs text-neutral-400">{radiusInputUnit}</span>
        </div>
        <div className="flex items-center gap-1 text-xs text-neutral-500">
          <span>{t('ruleEditor.geofence.latitude')}</span>
          <span className="font-mono tabular-nums">{lat ? lat.toFixed(5) : '—'}</span>
          <span className="ml-2">{t('ruleEditor.geofence.longitude')}</span>
          <span className="font-mono tabular-nums">{lon ? lon.toFixed(5) : '—'}</span>
        </div>
      </div>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('ruleEditor.geofence.setCenterHint')}</p>
      <div ref={containerRef} className="w-full rounded-lg overflow-hidden" style={{ height: 260 }} />
    </div>
  )
}

// ZoneGeofenceInner — polygon drawing using ZoneEditor
function ZoneGeofenceInner({ polygon, onChange }: { polygon?: string; onChange: (polygon: string) => void }) {
  const zoneData: ZoneData = (() => {
    if (polygon) {
      try {
        const poly = JSON.parse(polygon) as { type: 'Polygon'; coordinates: number[][][] }
        return { mode: 'polygon', polygon: poly }
      } catch {
        // fall through
      }
    }
    return { mode: 'polygon' }
  })()

  function handleZoneChange(zone: ZoneData) {
    if (zone.polygon) {
      onChange(JSON.stringify(zone.polygon))
    }
  }

  return (
    <ZoneEditor
      value={zoneData}
      onChange={handleZoneChange}
      minRadiusM={50}
      maxRadiusM={100000}
      enableHoles={false}
      className="text-sm"
    />
  )
}

// UnifiedGeofenceEditor — wraps CircleGeofenceInner / ZoneGeofenceInner with check/mode/shape selectors
export function UnifiedGeofenceEditor({
  value,
  onChange,
}: {
  value: UnifiedGeofenceValue
  onChange: (v: UnifiedGeofenceValue) => void
}) {
  const { t } = useTranslation()
  const selectClass =
    'text-xs border border-neutral-300 dark:border-neutral-600 rounded px-1.5 py-1 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100'

  return (
    <div className="space-y-3 border border-neutral-200 dark:border-neutral-700 rounded-lg p-3 bg-neutral-50 dark:bg-neutral-800/30">
      <div className="flex gap-2 flex-wrap">
        <label className="flex items-center gap-1 text-xs text-neutral-500">
          {t('ruleEditor.geofence.check')}
          <select
            value={value.check}
            onChange={e => onChange({ ...value, check: e.target.value as 'start' | 'end' | 'track' })}
            className={selectClass}
          >
            <option value="start">{t('ruleEditor.geofence.start')}</option>
            <option value="end">{t('ruleEditor.geofence.end')}</option>
            <option value="track">{t('ruleEditor.geofence.track')}</option>
          </select>
        </label>
        <label className="flex items-center gap-1 text-xs text-neutral-500">
          {t('ruleEditor.geofence.mode')}
          <select
            value={value.mode}
            onChange={e => onChange({ ...value, mode: e.target.value as 'inside' | 'outside' })}
            className={selectClass}
          >
            <option value="inside">{t('ruleEditor.geofence.inside')}</option>
            <option value="outside">{t('ruleEditor.geofence.outside')}</option>
          </select>
        </label>
        <label className="flex items-center gap-1 text-xs text-neutral-500">
          {t('ruleEditor.geofence.shape')}
          <select
            value={value.shape}
            onChange={e => onChange({ ...value, shape: e.target.value as 'circle' | 'polygon' })}
            className={selectClass}
          >
            <option value="circle">{t('ruleEditor.geofence.circle')}</option>
            <option value="polygon">{t('ruleEditor.geofence.polygon')}</option>
          </select>
        </label>
      </div>
      {value.shape === 'polygon' ? (
        <ZoneGeofenceInner polygon={value.polygon} onChange={polygon => onChange({ ...value, polygon })} />
      ) : (
        <CircleGeofenceInner
          lat={value.lat ?? 51.0}
          lon={value.lon ?? 10.0}
          radiusM={value.radius_m ?? 1000}
          onChange={(clat, clon, r) => onChange({ ...value, lat: clat, lon: clon, radius_m: r })}
        />
      )}
    </div>
  )
}
