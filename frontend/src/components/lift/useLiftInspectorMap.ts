import { useEffect, useMemo, useRef, useState } from 'react'
import type { StreamPoint } from '@/api/types'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { applyMapStyle } from '@/lib/applyMapStyle'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'

// Pause bridges only affect the track display, not candidate detection.
const PAUSE_GAP_THRESHOLD_S = 75

export function splitTrackAtGaps(streams: StreamPoint[], gapThresholdS: number): [number, number][][] {
  const segments: [number, number][][] = []
  let current: [number, number][] = []
  let prevTime: number | null = null

  for (const s of streams) {
    if (s.lat == null || s.lng == null) continue
    const t = s.time ? new Date(s.time).getTime() : null
    if (t !== null && prevTime !== null) {
      const dt = (t - prevTime) / 1000
      if (dt > gapThresholdS && current.length > 0) {
        segments.push(current)
        current = []
      }
    }
    current.push([s.lng!, s.lat!])
    if (t !== null) prevTime = t
  }
  if (current.length > 0) segments.push(current)
  return segments
}

export function useLiftInspectorMap(
  streams: StreamPoint[],
  baseStyle: Pick<UseBaseMapStyleResult, 'style' | 'styleKey'>,
) {
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = baseStyle
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const initMapRef = useRef<(() => void) | null>(null)
  const lastFitTrackKeyRef = useRef<string | null>(null)
  const [mapReady, setMapReady] = useState(false)
  const [styleVersion, setStyleVersion] = useState(0)
  const styleVersionRef = useRef(0)
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const appliedStyleKeyRef = useRef<string | null>(null)

  const gpsStreams = useMemo(
    () => streams.filter((s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null),
    [streams],
  )
  const hasStream = gpsStreams.length >= 2
  const continuousTrackCoords = useMemo(() => gpsStreams.map(s => [s.lng, s.lat] as [number, number]), [gpsStreams])
  const trackBoundsKey = useMemo(() => {
    if (continuousTrackCoords.length < 2) return ''
    const first = continuousTrackCoords[0]
    const last = continuousTrackCoords[continuousTrackCoords.length - 1]
    return `${continuousTrackCoords.length}:${first[0]},${first[1]}:${last[0]},${last[1]}`
  }, [continuousTrackCoords])
  const trackSegments = useMemo(() => splitTrackAtGaps(streams, PAUSE_GAP_THRESHOLD_S), [streams])

  const gapBridges = useMemo((): [number, number][][] => {
    if (trackSegments.length < 2) return []
    const bridges: [number, number][][] = []
    for (let i = 0; i < trackSegments.length - 1; i++) {
      const seg = trackSegments[i]
      const next = trackSegments[i + 1]
      if (seg.length > 0 && next.length > 0) {
        bridges.push([seg[seg.length - 1], next[0]])
      }
    }
    return bridges
  }, [trackSegments])

  const trackData = useMemo(
    () => ({
      track: {
        type: 'Feature' as const,
        geometry: { type: 'LineString' as const, coordinates: continuousTrackCoords },
        properties: {},
      },
      bridges: {
        type: 'Feature' as const,
        geometry: { type: 'MultiLineString' as const, coordinates: gapBridges },
        properties: {},
      },
    }),
    [continuousTrackCoords, gapBridges],
  )
  const trackDataRef = useRef(trackData)
  trackDataRef.current = trackData
  const mountedTrackDataRef = useRef<typeof trackData | null>(null)
  // Initialize once; refs let late styles and data seed the same map.
  useEffect(() => {
    const el = mapContainerRef.current
    if (!el) return

    let map: maplibregl.Map | null = null
    let disposed = false

    const addTrackLayer = (m: maplibregl.Map) => {
      if (m.getSource('inspector-track')) return
      const data = trackDataRef.current
      m.addSource('inspector-track', {
        type: 'geojson',
        data: data.track,
      })
      m.addLayer({
        id: 'inspector-track-line',
        type: 'line',
        source: 'inspector-track',
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: { 'line-color': '#999999', 'line-width': 2, 'line-opacity': 0.7 },
      })
      m.addSource('inspector-track-bridges', {
        type: 'geojson',
        data: data.bridges,
      })
      m.addLayer({
        id: 'inspector-track-bridges-line',
        type: 'line',
        source: 'inspector-track-bridges',
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': '#999999',
          'line-width': 2,
          'line-dasharray': [3, 3],
          'line-opacity': 0.7,
        },
      })

      mountedTrackDataRef.current = data
    }

    const onLoad = () => {
      if (!map) return
      map.resize()
      addTrackLayer(map)
      setMapReady(true)
    }
    const onStyleLoad = () => {
      if (!map) return
      addTrackLayer(map)
      // Record the new style before React flushes pending overlay effects.
      setStyleVersion(++styleVersionRef.current)
      setMapReady(r => (!r ? true : r))
    }
    const initMap = () => {
      if (disposed || map) return
      if (el.clientWidth === 0 || el.clientHeight === 0) return

      const style = resolvedStyleRef.current
      if (!style) return
      appliedStyleKeyRef.current = resolvedStyleKeyRef.current

      map = new maplibregl.Map({
        container: el,
        style,
        attributionControl: {},
        transformRequest: mapRequestTransform,
      })

      map.addControl(new maplibregl.NavigationControl(), 'top-right')
      map.on('load', onLoad)
      map.on('style.load', onStyleLoad)

      mapRef.current = map
    }

    initMapRef.current = initMap

    const ro = new ResizeObserver(() => {
      if (!map) {
        initMap()
      } else {
        map.resize()
      }
    })
    ro.observe(el)
    initMap()

    return () => {
      disposed = true
      ro.disconnect()
      initMapRef.current = null
      map?.off('load', onLoad)
      map?.off('style.load', onStyleLoad)
      map?.remove()
      mapRef.current = null
      mountedTrackDataRef.current = null
      lastFitTrackKeyRef.current = null
    }
  }, [])
  useEffect(() => {
    if (mapRef.current) return
    initMapRef.current?.()
  }, [resolvedStyleKey])

  useEffect(() => {
    const m = mapRef.current
    if (!m || !mapReady) return
    const track = m.getSource('inspector-track') as maplibregl.GeoJSONSource | undefined
    const bridges = m.getSource('inspector-track-bridges') as maplibregl.GeoJSONSource | undefined
    if (!track || !bridges) return
    if (mountedTrackDataRef.current !== trackData) {
      track.setData(trackData.track)
      bridges.setData(trackData.bridges)
      mountedTrackDataRef.current = trackData
    }
    // Preserve the viewport across style changes and identical track updates.
    if (continuousTrackCoords.length >= 2 && trackBoundsKey && lastFitTrackKeyRef.current !== trackBoundsKey) {
      const bounds = new maplibregl.LngLatBounds()
      for (const coord of continuousTrackCoords) bounds.extend(coord)
      m.fitBounds(bounds, { padding: 40, maxZoom: 16, animate: false })
      lastFitTrackKeyRef.current = trackBoundsKey
    }
  }, [continuousTrackCoords, trackData, mapReady, trackBoundsKey, styleVersion])
  useEffect(() => {
    applyMapStyle(mapRef.current, resolvedStyle, resolvedStyleKey, appliedStyleKeyRef)
  }, [resolvedStyle, resolvedStyleKey])
  useEffect(() => {
    const m = mapRef.current
    if (!m || !mapReady) return
    const markers: maplibregl.Marker[] = []
    const n = continuousTrackCoords.length
    if (n < 2) return
    const interval = Math.max(20, Math.floor(n / 15))
    for (let i = 0; i < n - 1; i += interval) {
      const [lng1, lat1] = continuousTrackCoords[i]
      const next = continuousTrackCoords[Math.min(i + 5, n - 1)]
      const [lng2, lat2] = next
      const bearingDeg = (Math.atan2(lng2 - lng1, lat2 - lat1) * 180) / Math.PI
      const el = document.createElement('div')
      el.style.pointerEvents = 'none'
      el.innerHTML =
        '<svg width="14" height="14" viewBox="0 0 20 20"><path d="M10 2 L16 16 L10 13 L4 16 Z" fill="#525252" stroke="#fff" stroke-width="1.2"/></svg>'
      const arrow = el.firstElementChild as SVGElement
      arrow.style.transform = `rotate(${bearingDeg}deg)`
      markers.push(new maplibregl.Marker({ element: el, rotationAlignment: 'map' }).setLngLat([lng1, lat1]).addTo(m))
    }
    return () => markers.forEach(mk => mk.remove())
  }, [continuousTrackCoords, mapReady, styleVersion])

  return { mapContainerRef, mapRef, mapReady, styleVersion, styleVersionRef, hasStream }
}
