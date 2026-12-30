import { useEffect, useMemo, useRef } from 'react'
import type { TFunction } from 'i18next'
import type { LiftCandidate, StreamPoint } from '@/api/types'
import * as maplibregl from '@/lib/maplibre'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { liftDisplayLabel } from './liftLabel'
import type { useLiftInspectorMap } from './useLiftInspectorMap'
import {
  liftColor,
  liftLayerRank,
  streamSegmentForLift,
  createEndpointMarkerEl,
  buildLiftPopupHTML,
  getConfidenceKey,
  ENDPOINT_COLOR_START,
  ENDPOINT_COLOR_END,
} from './liftInspectorPresentation'

const HIGHLIGHT_LAYER_ID = 'lift-highlight-line'

interface CandidateOverlayOptions {
  candidates: LiftCandidate[]
  streams: StreamPoint[]
  highlightedCandidateId: string | null
  onCandidateClick: (id: string) => void
  timezone?: string | null
  t: TFunction
  locale: string
}

// Only a newly created line needs interaction handlers.
function updateCandidateLine(
  m: maplibregl.Map,
  c: LiftCandidate,
  coords: [number, number][],
  isMounted: boolean,
): boolean {
  const sourceId = `lift-${c.id}`
  const layerId = `lift-line-${c.id}`
  if (coords.length < 2) {
    if (import.meta.env.DEV) {
      console.warn(
        `[LiftInspectorMap] candidate ${c.id} has only ${coords.length} GPS point(s) in stream — skipping map layer`,
      )
    }
    return false
  }

  const data = {
    type: 'Feature' as const,
    geometry: { type: 'LineString' as const, coordinates: coords },
    properties: { candidateId: c.id },
  }
  if (isMounted) {
    const src = m.getSource(sourceId) as maplibregl.GeoJSONSource | undefined
    src?.setData(data)
    if (m.getLayer(layerId)) {
      m.setPaintProperty(layerId, 'line-color', liftColor(c))
      m.setPaintProperty(layerId, 'line-width', 4)
      m.setPaintProperty(layerId, 'line-dasharray', c.rejected_by_user ? [4, 3] : [1, 0])
    }
    return false
  }

  m.addSource(sourceId, {
    type: 'geojson',
    data,
  })
  m.addLayer({
    id: layerId,
    type: 'line',
    source: sourceId,
    layout: { 'line-join': 'round', 'line-cap': 'round' },
    paint: {
      'line-color': liftColor(c),
      'line-width': 4,
      'line-opacity': 0.9,
      ...(c.rejected_by_user ? { 'line-dasharray': [4, 3] } : {}),
    },
  })
  return true
}

export function useLiftCandidateOverlays(
  {
    mapRef,
    mapReady,
    styleVersion,
    styleVersionRef,
  }: Pick<ReturnType<typeof useLiftInspectorMap>, 'mapRef' | 'mapReady' | 'styleVersion' | 'styleVersionRef'>,
  { candidates, streams, highlightedCandidateId, onCandidateClick, timezone, t, locale }: CandidateOverlayOptions,
) {
  const { formatDistanceCompact, formatElevation } = useUnitFormatters()
  const mountedCandidateLinesRef = useRef(new Map<string, () => void>())
  const mountedStyleVersionRef = useRef(0)
  const mountedLiftMarkersRef = useRef<Map<string, [maplibregl.Marker, maplibregl.Marker]>>(new Map())
  const popupRef = useRef<maplibregl.Popup | null>(null)
  // Handlers outlive a render; popup content reads the current candidate and locale.
  const candidatesRef = useRef<LiftCandidate[]>([])
  candidatesRef.current = candidates
  const popupTextRef = useRef({ t, locale, timezone, formatDistanceCompact, formatElevation })
  popupTextRef.current = { t, locale, timezone, formatDistanceCompact, formatElevation }
  const openLiftPopup = (
    m: maplibregl.Map,
    lngLat: [number, number],
    c: LiftCandidate,
    idLabel: string,
    origin: 'start' | 'end' | 'line',
  ) => {
    if (popupRef.current) {
      popupRef.current.remove()
    }
    const popupText = popupTextRef.current
    popupRef.current = new maplibregl.Popup({ offset: 12, closeButton: true, closeOnClick: false, maxWidth: '260px' })
      .setLngLat(lngLat)
      .setHTML(
        buildLiftPopupHTML(c, idLabel, liftDisplayLabel(c), origin, {
          confidenceLabel: popupText.t(`lift.review.confidence.${getConfidenceKey(c)}.label`),
          status: c.rejected_by_user
            ? popupText.t('lift.inspector.status.rejected')
            : c.confirmed
              ? popupText.t('lift.review.status.confirmed')
              : popupText.t('lift.review.status.open'),
          start: popupText.t('lift.inspector.popup.start'),
          end: popupText.t('lift.inspector.popup.end'),
          locale: popupText.locale,
          timezone: popupText.timezone,
          distance: popupText.formatDistanceCompact(c.distance_m),
          ascent: `+${popupText.formatElevation(c.ascent_m)}`,
          descentPart: (c.descent_m ?? 0) > 0 ? ` · −${popupText.formatElevation(c.descent_m)}` : '',
        }),
      )
      .addTo(m)
  }
  const candidateCoords = useMemo(() => {
    const map = new Map<string, [number, number][]>()
    for (const c of candidates) {
      map.set(c.id, streamSegmentForLift(streams, c.started_at, c.ended_at))
    }
    return map
  }, [candidates, streams])

  const orderedCandidates = useMemo(
    () => [...candidates].sort((a, b) => liftLayerRank(a) - liftLayerRank(b)),
    [candidates],
  )

  const candidateSignature = useMemo(
    () =>
      candidates
        .map(c =>
          [c.id, c.source, c.confirmed, c.rejected_by_user, c.started_at, c.ended_at, c.ascent_m, c.descent_m].join(
            ':',
          ),
        )
        .join('|'),
    [candidates],
  )
  useEffect(() => {
    const m = mapRef.current
    // isStyleLoaded() can be transiently false after adding track sources.
    if (!m || !mapReady) return

    const mounted = mountedCandidateLinesRef.current
    // Invalidate once per actual style load, even if a candidate render commits
    // before React processes styleVersion. Delegated listeners survive styles.
    if (mountedStyleVersionRef.current !== styleVersionRef.current) {
      for (const dispose of mounted.values()) dispose()
      mounted.clear()
      mountedStyleVersionRef.current = styleVersionRef.current
    }

    const incoming = new Set(candidates.map(c => c.id))
    for (const [oldId, dispose] of mounted) {
      if (!incoming.has(oldId)) {
        if (m.getLayer(`lift-line-${oldId}`)) m.removeLayer(`lift-line-${oldId}`)
        if (m.getSource(`lift-${oldId}`)) m.removeSource(`lift-${oldId}`)
        dispose()
        mounted.delete(oldId)
      }
    }

    for (const c of orderedCandidates) {
      const layerId = `lift-line-${c.id}`
      const coords = candidateCoords.get(c.id) ?? []

      if (!updateCandidateLine(m, c, coords, mounted.has(c.id))) continue
      const click = m.on('click', layerId, e => {
        onCandidateClick(c.id)
        const cur = candidatesRef.current.find(x => x.id === c.id) ?? c
        const idx = candidatesRef.current.findIndex(x => x.id === c.id)
        const idLabel = idx >= 0 ? `L${String(idx + 1).padStart(2, '0')}` : c.id.slice(0, 8)
        openLiftPopup(m, e.lngLat.toArray() as [number, number], cur, idLabel, 'line')
      })
      const enter = m.on('mouseenter', layerId, () => {
        m.getCanvas().style.cursor = 'pointer'
      })
      const leave = m.on('mouseleave', layerId, () => {
        m.getCanvas().style.cursor = ''
      })
      mounted.set(c.id, () => {
        click.unsubscribe()
        enter.unsubscribe()
        leave.unsubscribe()
      })
    }
  }, [candidates, orderedCandidates, candidateCoords, mapReady, styleVersion])

  useEffect(() => {
    const m = mapRef.current
    if (!m || !mapReady || !m.getLayer(HIGHLIGHT_LAYER_ID)) return
    m.moveLayer(HIGHLIGHT_LAYER_ID)
  }, [candidateSignature, mapReady, styleVersion])

  useEffect(() => {
    popupRef.current?.remove()
    popupRef.current = null
  }, [candidateSignature])
  useEffect(() => {
    const m = mapRef.current
    if (!m || !mapReady) return
    const sourceId = 'lift-highlight'
    const layerId = HIGHLIGHT_LAYER_ID
    const selected = highlightedCandidateId ? candidates.find(c => c.id === highlightedCandidateId) : null
    const coords = selected ? (candidateCoords.get(selected.id) ?? []) : []
    const data = {
      type: 'Feature' as const,
      geometry: { type: 'LineString' as const, coordinates: coords.length >= 2 ? coords : [] },
      properties: {},
    }
    if (!m.getSource(sourceId)) {
      m.addSource(sourceId, { type: 'geojson', data })
    } else {
      const src = m.getSource(sourceId) as maplibregl.GeoJSONSource | undefined
      src?.setData(data)
    }
    if (!m.getLayer(layerId)) {
      m.addLayer({
        id: layerId,
        type: 'line',
        source: sourceId,
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': '#e879f9',
          'line-width': 8,
          'line-opacity': 0.95,
        },
      })
    }
    m.moveLayer(layerId)
  }, [highlightedCandidateId, candidates, candidateCoords, mapReady, styleVersion])
  // Endpoint markers are independent of map styles and remain mounted on style changes.
  useEffect(() => {
    const m = mapRef.current
    if (!m || !mapReady) return

    const incoming = new Set(candidates.map(c => c.id))
    for (const [oldId, [s, e]] of mountedLiftMarkersRef.current) {
      if (!incoming.has(oldId)) {
        s.remove()
        e.remove()
        mountedLiftMarkersRef.current.delete(oldId)
      }
    }

    for (const c of candidates) {
      const coords = candidateCoords.get(c.id) ?? []
      if (coords.length < 2) continue

      const startCoord = coords[0]
      const endCoord = coords[coords.length - 1]
      const existing = mountedLiftMarkersRef.current.get(c.id)

      if (existing) {
        existing[0].setLngLat(startCoord)
        existing[1].setLngLat(endCoord)
        continue
      }

      const startEl = createEndpointMarkerEl(ENDPOINT_COLOR_START)
      const endEl = createEndpointMarkerEl(ENDPOINT_COLOR_END)
      startEl.title = t('lift.inspector.endpoint.start')
      endEl.title = t('lift.inspector.endpoint.end')

      const handleEndpointClick = (origin: 'start' | 'end', coord: [number, number]) => (ev: MouseEvent) => {
        ev.stopPropagation()
        const cur = candidatesRef.current.find(x => x.id === c.id) ?? c
        const idx = candidatesRef.current.findIndex(x => x.id === c.id)
        const idLabel = idx >= 0 ? `L${String(idx + 1).padStart(2, '0')}` : c.id.slice(0, 8)
        onCandidateClick(c.id)
        openLiftPopup(m, coord, cur, idLabel, origin)
      }
      startEl.addEventListener('click', handleEndpointClick('start', startCoord))
      endEl.addEventListener('click', handleEndpointClick('end', endCoord))

      const startMarker = new maplibregl.Marker({ element: startEl }).setLngLat(startCoord).addTo(m)
      const endMarker = new maplibregl.Marker({ element: endEl }).setLngLat(endCoord).addTo(m)
      mountedLiftMarkersRef.current.set(c.id, [startMarker, endMarker])
    }
    return undefined
  }, [candidates, candidateCoords, mapReady])
  useEffect(() => {
    return () => {
      for (const dispose of mountedCandidateLinesRef.current.values()) dispose()
      mountedCandidateLinesRef.current.clear()
      for (const [, [s, e]] of mountedLiftMarkersRef.current) {
        s.remove()
        e.remove()
      }
      mountedLiftMarkersRef.current.clear()
      popupRef.current?.remove()
      popupRef.current = null
    }
  }, [])
}
