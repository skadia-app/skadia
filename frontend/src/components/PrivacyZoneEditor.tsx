import { useRef, useEffect, useState, useCallback } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { setMapEditorCursor } from '@/lib/mapEditorCursor'
import { createPrivacyZone, updatePrivacyZone, type PrivacyZone, type SavedPrivacyZone } from '@/api/privacy'
import ColorPicker from '@/components/ColorPicker'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import { clampToCircle, pointInPolygon, centroid, haversineM } from '@/lib/geoUtils'
import { useZoneEditorMap } from '@/hooks/useZoneEditorMap'
import { useZonePreview } from '@/hooks/useZonePreview'
import { ZonePreviewNotes } from '@/components/ZonePreviewNotes'
import { PRIVACY_CIRCLE_CORNERS, privacyCircleCorners, privacyZoneCorners } from '@/lib/privacyZoneShape'
import { useCommittedRef } from '@/hooks/useCommittedRef'
import {
  addZoneShapeLayers,
  createZonePinMarker,
  fitDrawingBounds,
  nearFirstVertex,
  replaceVertexMarkers,
  restoreZoneDrawing,
  setCircleDrawing,
  setRingDrawing,
  setShapeColor,
  setZoneDrawingMode,
} from '@/lib/zoneMapDrawing'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { DEFAULT_PRIVACY_ZONE_COLOR, safeCssColor } from '@/lib/cssColor'

interface Props {
  zone: PrivacyZone | null
  onClose: () => void
  /** Called instead of onClose once the zone is stored. */
  onSaved: (zone: SavedPrivacyZone) => void
}

type ZoneMode = 'circle' | 'polygon'

export default function PrivacyZoneEditor({ zone, onClose, onSaved }: Props) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const { addToast } = useToast()
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const markerRef = useRef<maplibregl.Marker | null>(null) // circle center or polygon polygon
  const pinMarkerRef = useRef<maplibregl.Marker | null>(null) // offset pin (blue)
  const preview = useZonePreview(mapRef, zone?.id)
  const { setOutline } = preview
  // Polygon vertex marker list
  const polyMarkersRef = useRef<maplibregl.Marker[]>([])
  // true while a vertex is being dragged; do not recreate markers in useEffect
  const isDraggingVertexRef = useRef(false)

  const initialMode: ZoneMode = zone?.zone_type === 'polygon' ? 'polygon' : 'circle'

  const [name, setName] = useState(zone?.name ?? '')
  const [lat, setLat] = useState(zone?.lat ?? 51.16)
  const [lng, setLng] = useState(zone?.lng ?? 10.45)
  const [radius, setRadius] = useState(zone?.radius_m ?? 200)
  // The picker only produces hex colors; a stored value that is not one starts as the default.
  const [color, setColor] = useState(() => safeCssColor(zone?.color, DEFAULT_PRIVACY_ZONE_COLOR))
  const [zoneMode, setZoneMode] = useState<ZoneMode>(initialMode)
  const hasInitialPosition = zone != null

  // Offset-Pin state
  // When offsetPinEnabled=true: pinLat/pinLng = true home location (stored as lat/lng in DB)
  //                              zone center/polygon = visual masking boundary
  // When offsetPinEnabled=false: zone center == pin (legacy behaviour)
  const [offsetPinEnabled, setOffsetPinEnabled] = useState(false)
  // An untouched disabled toggle preserves the stored point; an explicit switch-off resets it.
  const [resetPinToCenter, setResetPinToCenter] = useState(false)
  // Pin position (true location); defaults to zone center when toggled on
  const [pinLat, setPinLat] = useState(zone?.lat ?? 51.16)
  const [pinLng, setPinLng] = useState(zone?.lng ?? 10.45)

  // Polygon points: load initial values from GeoJSON when editing a polygon zone
  const parseInitialPolygon = () => (zone ? privacyZoneCorners(zone) : [])

  const [polygonPoints, setPolygonPoints] = useState<[number, number][]>(parseInitialPolygon)
  const [polygonClosed, setPolygonClosed] = useState(zone?.zone_type === 'polygon' && (zone.polygon ?? '').length > 0)

  // Refs for values needed by MapLibre event handlers
  const zoneModeRef = useRef<ZoneMode>(initialMode)
  const polygonClosedRef = useRef(polygonClosed)
  const colorRef = useCommittedRef(color)
  const offsetPinEnabledRef = useCommittedRef(offsetPinEnabled)
  const pinLatRef = useCommittedRef(pinLat)
  const pinLngRef = useCommittedRef(pinLng)
  const latRef = useCommittedRef(lat)
  const lngRef = useCommittedRef(lng)
  const radiusRef = useCommittedRef(radius)
  const polygonPointsRef = useCommittedRef(polygonPoints)

  const createMut = useMutation({
    mutationFn: createPrivacyZone,
    onSuccess: saved => {
      addToast({ type: 'success', title: t('privacyZones.editor.created') })
      onSaved(saved)
    },
    onError: error => {
      addToast({
        type: 'error',
        title: t('privacyZones.editor.createFailed'),
        message: error instanceof Error ? error.message : t('common.unknownError'),
      })
    },
  })

  const updateMut = useMutation({
    mutationFn: ({ id, data }: { id: string; data: Parameters<typeof updatePrivacyZone>[1] }) =>
      updatePrivacyZone(id, data),
    onSuccess: saved => {
      addToast({ type: 'success', title: t('privacyZones.editor.updated') })
      onSaved(saved)
    },
    onError: error => {
      addToast({
        type: 'error',
        title: t('privacyZones.editor.updateFailed'),
        message: error instanceof Error ? error.message : t('common.unknownError'),
      })
    },
  })

  /** The own pin of a stored polygon, as long as it lies inside the outline on the map. */
  function storedPinInside(outline: [number, number][]): [number, number] | null {
    if (zone?.zone_type !== 'polygon') return null
    const pin: [number, number] = [zone.lng, zone.lat]
    return pointInPolygon(pin, outline) ? pin : null
  }

  function buildPolygonGeoJSON(points: [number, number][]): string {
    // GeoJSON polygons need a closed ring: first point == last point
    const ring = [...points, points[0]]
    return JSON.stringify({ type: 'Polygon', coordinates: [ring] })
  }

  function handleSave() {
    const trimmed = name.trim()
    if (!trimmed) return

    // When offset pin is enabled: lat/lng in DB = pin (true position)
    //                             polygon/zone geometry = masking boundary
    // When offset pin disabled: lat/lng = zone center (legacy)
    // A pin outside the zone goes back to its center, as the editor says.
    const center: [number, number] = zoneMode === 'polygon' ? centroid(polygonPoints) : [lng, lat]
    const [saveLng, saveLat] = offsetPinEnabled && pinInsideZone ? [pinLng, pinLat] : center

    if (zoneMode === 'circle') {
      // When offset is enabled for a circle, convert to polygon so pin and boundary
      // can be stored independently (circle uses center for both lat/lng and geometry)
      if (offsetPinEnabled) {
        // Convert circle to polygon, stored as polygon type
        const polygonGeoJSON = buildPolygonGeoJSON(privacyCircleCorners([lng, lat], radius))
        if (zone) {
          updateMut.mutate({
            id: zone.id,
            data: {
              name: trimmed,
              lat: saveLat,
              lng: saveLng,
              radius_m: radius,
              color,
              zone_type: 'polygon',
              polygon: polygonGeoJSON,
            },
          })
        } else {
          createMut.mutate({
            name: trimmed,
            lat: saveLat,
            lng: saveLng,
            radius_m: radius,
            color,
            zone_type: 'polygon',
            polygon: polygonGeoJSON,
          })
        }
      } else {
        if (zone) {
          updateMut.mutate({
            id: zone.id,
            data: { name: trimmed, lat, lng, radius_m: radius, color, zone_type: 'circle', polygon: undefined },
          })
        } else {
          createMut.mutate({ name: trimmed, lat, lng, radius_m: radius, color, zone_type: 'circle' })
        }
      }
    } else {
      // Polygon mode
      if (polygonPoints.length < 3 || !polygonClosed) return
      const polygonGeoJSON = buildPolygonGeoJSON(polygonPoints)
      const ownPin = resetPinToCenter ? null : storedPinInside(polygonPoints)
      const [finalLng, finalLat] = offsetPinEnabled ? [saveLng, saveLat] : (ownPin ?? centroid(polygonPoints))
      // The response can round the vertices. Sending them back would move the boundary.
      if (zone?.zone_type === 'polygon' && polygonGeoJSON === buildPolygonGeoJSON(parseInitialPolygon())) {
        const pin = offsetPinEnabled || resetPinToCenter ? { lat: finalLat, lng: finalLng } : {}
        updateMut.mutate({ id: zone.id, data: { name: trimmed, color, ...pin } })
        return
      }
      if (zone) {
        updateMut.mutate({
          id: zone.id,
          data: {
            name: trimmed,
            lat: finalLat,
            lng: finalLng,
            radius_m: 200,
            color,
            zone_type: 'polygon',
            polygon: polygonGeoJSON,
          },
        })
      } else {
        createMut.mutate({
          name: trimmed,
          lat: finalLat,
          lng: finalLng,
          radius_m: 200,
          color,
          zone_type: 'polygon',
          polygon: polygonGeoJSON,
        })
      }
    }
  }

  // Update circle overlay color and size
  function updateCircle(map: maplibregl.Map, center: [number, number], r: number, c: string) {
    setCircleDrawing(map, 'zone-circle', center, r, PRIVACY_CIRCLE_CORNERS)
    setOutline(privacyCircleCorners(center, r))
    setShapeColor(map, 'zone-circle-fill', 'zone-circle-border', c)
  }

  const updatePolygonLayer = useCallback(
    (map: maplibregl.Map, points: [number, number][], closed: boolean, c: string) => {
      if (setRingDrawing(map, 'zone-polygon', points, closed)) {
        setShapeColor(map, 'zone-polygon-fill', 'zone-polygon-line', c)
      }
      setOutline(closed ? points : [])
    },
    [setOutline],
  )

  const updateVertexMarkers = useCallback((map: maplibregl.Map, points: [number, number][], c: string) => {
    polyMarkersRef.current = replaceVertexMarkers(map, polyMarkersRef.current, points, {
      color: safeCssColor(c, DEFAULT_PRIVACY_ZONE_COLOR),
      size: 10,
      cursor: 'pointer',
      onDragStart: () => {
        isDraggingVertexRef.current = true
      },
      onDrag: (idx, position) => {
        const updated = [...polygonPointsRef.current]
        updated[idx] = position
        polygonPointsRef.current = updated
        updatePolygonLayer(map, updated, polygonClosedRef.current, colorRef.current)
        if (offsetPinEnabledRef.current) clampPinToPolygon(map, updated)
      },
      onDragEnd: () => {
        isDraggingVertexRef.current = false
        setPolygonPoints([...polygonPointsRef.current])
      },
    })
  }, [])

  /**
   * Clamp pin to inside polygon (or centroid if outside).
   * Called when polygon vertices move.
   */
  function clampPinToPolygon(_map: maplibregl.Map, pts: [number, number][]) {
    const pin: [number, number] = [pinLngRef.current, pinLatRef.current]
    if (!pointInPolygon(pin, pts)) {
      const c = centroid(pts)
      setPinLat(c[1])
      setPinLng(c[0])
      pinLatRef.current = c[1]
      pinLngRef.current = c[0]
      pinMarkerRef.current?.setLngLat(c)
    }
  }

  /** Create or move the offset pin marker */
  const syncPinMarker = useCallback((map: maplibregl.Map, lngLat: [number, number]) => {
    if (pinMarkerRef.current) {
      pinMarkerRef.current.setLngLat(lngLat)
      return
    }
    const marker = createZonePinMarker(map, lngLat, t('privacyZones.editor.precisePinTitle'))

    marker.on('dragend', () => {
      const pos = marker.getLngLat()
      let newLat = pos.lat
      let newLng = pos.lng

      // Clamp pin to stay inside zone
      if (zoneModeRef.current === 'circle') {
        const clamped = clampToCircle([newLng, newLat], [lngRef.current, latRef.current], radiusRef.current)
        newLng = clamped[0]
        newLat = clamped[1]
        marker.setLngLat([newLng, newLat])
      } else if (zoneModeRef.current === 'polygon' && polygonPointsRef.current.length >= 3) {
        if (!pointInPolygon([newLng, newLat], polygonPointsRef.current)) {
          const c = centroid(polygonPointsRef.current)
          newLng = c[0]
          newLat = c[1]
          marker.setLngLat([newLng, newLat])
        }
      }

      setPinLat(newLat)
      setPinLng(newLng)
      pinLatRef.current = newLat
      pinLngRef.current = newLng
    })

    pinMarkerRef.current = marker
  }, [])

  function placeCenterMarker(map: maplibregl.Map, center: [number, number]) {
    if (markerRef.current) {
      markerRef.current.setLngLat(center)
      return
    }
    const marker = new maplibregl.Marker({ color: colorRef.current, draggable: true }).setLngLat(center).addTo(map)
    marker.on('drag', () => {
      const pos = marker.getLngLat()
      updateCircle(map, [pos.lng, pos.lat], radiusRef.current, colorRef.current)
    })
    marker.on('dragend', () => handleCenterDragEnd(marker, map))
    markerRef.current = marker
  }

  function handleCenterDragEnd(marker: maplibregl.Marker, map: maplibregl.Map) {
    const pos = marker.getLngLat()
    setLat(pos.lat)
    setLng(pos.lng)
    latRef.current = pos.lat
    lngRef.current = pos.lng
    updateCircle(map, [pos.lng, pos.lat], radiusRef.current, colorRef.current)
    if (offsetPinEnabledRef.current) {
      const clamped = clampToCircle([pinLngRef.current, pinLatRef.current], [pos.lng, pos.lat], radiusRef.current)
      setPinLat(clamped[1])
      setPinLng(clamped[0])
      pinLatRef.current = clamped[1]
      pinLngRef.current = clamped[0]
      pinMarkerRef.current?.setLngLat(clamped)
    }
  }

  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  useZoneEditorMap({
    containerRef: mapContainerRef,
    mapRef,
    style: resolvedStyle,
    styleKey: resolvedStyleKey,
    center: [lng, lat],
    zoom: hasInitialPosition ? 14 : 6,
    cursorScope: 'pze',
    isDrawing: () => zoneModeRef.current === 'polygon' && !polygonClosedRef.current,
    attach: map => {
      preview.attach(map)
      restoreZoneDrawing(map, first => {
        preview.restore(map)
        addZoneShapeLayers(
          map,
          'zone',
          zoneModeRef.current,
          [lngRef.current, latRef.current],
          radiusRef.current,
          colorRef.current,
          0.6,
          { filled: false },
        )
        if (zoneModeRef.current === 'circle') {
          const center: [number, number] = [lngRef.current, latRef.current]
          updateCircle(map, center, radiusRef.current, colorRef.current)
          if (first && hasInitialPosition) {
            placeCenterMarker(map, center)
            fitDrawingBounds(map, privacyCircleCorners(center, radiusRef.current))
          }
          return
        }

        if (polygonPointsRef.current.length > 0) {
          updatePolygonLayer(map, polygonPointsRef.current, polygonClosedRef.current, colorRef.current)
          if (first && polygonPointsRef.current.length >= 3) {
            updateVertexMarkers(map, polygonPointsRef.current, colorRef.current)
            fitDrawingBounds(map, polygonPointsRef.current)
          }
        }
      })

      // Click handler: mode-specific behavior
      map.on('click', e => {
        if (zoneModeRef.current === 'circle') {
          const newLat = e.lngLat.lat
          const newLng = e.lngLat.lng
          setLat(newLat)
          setLng(newLng)
          latRef.current = newLat
          lngRef.current = newLng

          placeCenterMarker(map, [newLng, newLat])
          updateCircle(map, [newLng, newLat], radiusRef.current, colorRef.current)

          // Place pin at same location if offset not yet initialised
          if (offsetPinEnabledRef.current && !pinMarkerRef.current) {
            syncPinMarker(map, [newLng, newLat])
          }
        } else {
          // Polygon mode: only add points while still open
          if (polygonClosedRef.current) return
          const pts = polygonPointsRef.current
          // Click near the first point (>=3 points) to close the polygon automatically
          if (nearFirstVertex(map, pts, [e.lngLat.lng, e.lngLat.lat])) {
            polygonClosedRef.current = true
            setPolygonClosed(true)
            updatePolygonLayer(map, pts, true, colorRef.current)
            return
          }
          const updated: [number, number][] = [...pts, [e.lngLat.lng, e.lngLat.lat]]
          polygonPointsRef.current = updated
          setPolygonPoints(updated)
          updatePolygonLayer(map, updated, false, colorRef.current)
          updateVertexMarkers(map, updated, colorRef.current)
        }
      })

      // Double-click closes the polygon
      map.on('dblclick', e => {
        if (zoneModeRef.current !== 'polygon' || polygonClosedRef.current) return
        e.preventDefault() // Prevent zoom
        const pts = polygonPointsRef.current
        if (pts.length < 3) return
        polygonClosedRef.current = true
        setPolygonClosed(true)
        updatePolygonLayer(map, pts, true, colorRef.current)
        // Place pin at centroid if offset mode is enabled
        if (offsetPinEnabledRef.current && !pinMarkerRef.current) {
          const c = centroid(pts)
          setPinLat(c[1])
          setPinLng(c[0])
          pinLatRef.current = c[1]
          pinLngRef.current = c[0]
          syncPinMarker(map, c)
        }
      })

      return () => {
        pinMarkerRef.current = null
        polyMarkersRef.current = []
      }
    },
  })

  // Sync zoneMode ref and layer visibility
  useEffect(() => {
    zoneModeRef.current = zoneMode
    const map = mapRef.current
    if (!map) return

    setMapEditorCursor(mapContainerRef.current!, 'pze', 'crosshair')

    setZoneDrawingMode(map, 'zone', zoneMode)

    if (zoneMode === 'circle') {
      // Remove polygon markers
      polyMarkersRef.current.forEach(m => m.remove())
      polyMarkersRef.current = []
      updateCircle(map, [lng, lat], radius, color)
    } else {
      // Remove circle marker
      if (markerRef.current) {
        markerRef.current.remove()
        markerRef.current = null
      }
      // Show existing polygon points
      updatePolygonLayer(map, polygonPoints, polygonClosed, color)
      updateVertexMarkers(map, polygonPoints, color)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [zoneMode])

  // Update circle when radius or color changes
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    colorRef.current = color
    if (zoneMode === 'circle') {
      updateCircle(map, [lng, lat], radius, color)
    } else {
      updatePolygonLayer(map, polygonPoints, polygonClosed, color)
      // Update vertex marker color
      updateVertexMarkers(map, polygonPoints, color)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [radius, lat, lng, color])

  // Update polygon points; redraw layer and markers
  useEffect(() => {
    const map = mapRef.current
    if (!map || zoneMode !== 'polygon') return

    updatePolygonLayer(map, polygonPoints, polygonClosed, color)
    // Do not recreate markers while a vertex is being dragged;
    // that would destroy the active drag marker
    if (!isDraggingVertexRef.current) {
      updateVertexMarkers(map, polygonPoints, color)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [polygonPoints, polygonClosed])

  // Keep polygonClosed ref in sync
  useEffect(() => {
    polygonClosedRef.current = polygonClosed
  }, [polygonClosed])

  // Handle offset-pin toggle
  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    if (offsetPinEnabled) {
      // Without a pin of its own the zone gets one at its center.
      const hasArea = zoneMode === 'polygon' && polygonPoints.length >= 3
      const [initLng, initLat] = hasArea ? (storedPinInside(polygonPoints) ?? centroid(polygonPoints)) : [lng, lat]
      setPinLat(initLat)
      setPinLng(initLng)
      pinLatRef.current = initLat
      pinLngRef.current = initLng
      syncPinMarker(map, [initLng, initLat])
    } else {
      // Remove pin marker
      if (pinMarkerRef.current) {
        pinMarkerRef.current.remove()
        pinMarkerRef.current = null
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [offsetPinEnabled])

  function handleClosePolygon() {
    if (polygonPoints.length < 3 || polygonClosed) return
    setPolygonClosed(true)
    polygonClosedRef.current = true
    const map = mapRef.current
    if (map) {
      updatePolygonLayer(map, polygonPoints, true, color)
    }
    // If offset pin enabled, place pin at centroid
    if (offsetPinEnabled && !pinMarkerRef.current && map) {
      const c = centroid(polygonPoints)
      setPinLat(c[1])
      setPinLng(c[0])
      pinLatRef.current = c[1]
      pinLngRef.current = c[0]
      syncPinMarker(map, c)
    }
  }

  function handleResetPolygon() {
    setPolygonPoints([])
    setPolygonClosed(false)
    polygonClosedRef.current = false
    polygonPointsRef.current = []
    const map = mapRef.current
    if (map) {
      updatePolygonLayer(map, [], false, color)
      polyMarkersRef.current.forEach(m => m.remove())
      polyMarkersRef.current = []
    }
  }

  function shapeChanged(): boolean {
    if (!zone || zoneMode !== initialMode) return true
    if (zoneMode === 'circle') return lat !== zone.lat || lng !== zone.lng || radius !== zone.radius_m
    return !polygonClosed || JSON.stringify(polygonPoints) !== JSON.stringify(parseInitialPolygon())
  }

  const isSaving = createMut.isPending || updateMut.isPending

  const canSave = name.trim().length > 0 && (zoneMode === 'circle' || (polygonPoints.length >= 3 && polygonClosed))

  // Check if pin is inside zone (for validation hint)
  const pinInsideZone = (() => {
    if (!offsetPinEnabled) return true
    if (zoneMode === 'circle') {
      return haversineM(pinLat, pinLng, lat, lng) <= radius
    } else if (polygonPoints.length >= 3) {
      return pointInPolygon([pinLng, pinLat], polygonPoints)
    }
    return true
  })()

  return (
    <div className="space-y-4">
      {/* Mode toggle */}
      <div className="flex gap-2">
        <button
          onClick={() => setZoneMode('circle')}
          className={`flex-1 px-4 py-2 rounded-lg text-sm font-medium cursor-pointer transition-colors border ${
            zoneMode === 'circle'
              ? 'bg-accent-DEFAULT border-accent-DEFAULT text-white'
              : 'border-neutral-300 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800'
          }`}
        >
          {t('privacyZones.editor.circle')}
        </button>
        <button
          onClick={() => setZoneMode('polygon')}
          className={`flex-1 px-4 py-2 rounded-lg text-sm font-medium cursor-pointer transition-colors border ${
            zoneMode === 'polygon'
              ? 'bg-accent-DEFAULT border-accent-DEFAULT text-white'
              : 'border-neutral-300 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800'
          }`}
        >
          {t('privacyZones.editor.polygon')}
        </button>
      </div>

      {/* Map */}
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
        <div ref={mapContainerRef} className="h-[400px] w-full" />
      </div>

      <ZonePreviewNotes
        preview={preview}
        open={zoneMode === 'polygon' && !polygonClosed}
        stored={zone != null}
        changed={shapeChanged()}
        active={zone?.is_active ?? true}
      />

      {/* Mode-specific hint */}
      {zoneMode === 'circle' ? (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('privacyZones.editor.circleHint')}</p>
      ) : (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">
          {polygonClosed
            ? t('privacyZones.editor.polygonDone')
            : polygonPoints.length < 3
              ? t('privacyZones.editor.addVerticesHint', { count: polygonPoints.length })
              : t('privacyZones.editor.closePolygonHint', { count: polygonPoints.length })}
        </p>
      )}

      {/* Polygon controls */}
      {zoneMode === 'polygon' && (
        <div className="flex gap-2">
          <button
            onClick={handleClosePolygon}
            disabled={polygonPoints.length < 3 || polygonClosed}
            className="px-3 py-1.5 rounded-lg text-sm font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors"
          >
            {t('privacyZones.editor.closePolygon')}
          </button>
          <button
            onClick={handleResetPolygon}
            disabled={polygonPoints.length === 0}
            className="px-3 py-1.5 rounded-lg text-sm font-medium border border-red-200 dark:border-red-900 text-red-600 dark:text-red-400 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed hover:bg-red-50 dark:hover:bg-red-950 transition-colors"
          >
            {t('privacyZones.editor.reset')}
          </button>
          <span className="ml-auto self-center text-sm text-neutral-400 tabular-nums">
            {t('privacyZones.editor.vertexCount', { count: polygonPoints.length })}
          </span>
        </div>
      )}

      {/* Name */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('privacyZones.editor.name')}
        </label>
        <input
          type="text"
          value={name}
          onChange={e => setName(e.target.value)}
          placeholder={t('privacyZones.editor.namePlaceholder')}
          className="w-full border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
      </div>

      {/* Radius slider (circle mode only) */}
      {zoneMode === 'circle' && (
        <div>
          <div className="flex items-center justify-between mb-1">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('privacyZones.editor.radius')}
            </label>
            <span className="text-sm text-neutral-500 tabular-nums">{formatDistanceCompact(radius)}</span>
          </div>
          <input
            type="range"
            min={100}
            max={1000}
            step={50}
            value={radius}
            onChange={e => setRadius(Number(e.target.value))}
            className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
          />
          <div className="flex justify-between text-xs text-neutral-400 mt-1">
            <span>{formatDistanceCompact(100)}</span>
            <span>{formatDistanceCompact(1000)}</span>
          </div>
        </div>
      )}

      {/* Offset-Pin Toggle */}
      <div className="rounded-lg border border-neutral-200 dark:border-neutral-700 p-3 space-y-2">
        <div className="flex items-center gap-3">
          <Toggle
            checked={offsetPinEnabled}
            onChange={enabled => {
              setOffsetPinEnabled(enabled)
              setResetPinToCenter(!enabled)
            }}
            color="#3B82F6"
            aria-label={t('privacyZones.editor.enableOffsetPin')}
          />
          <span className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('privacyZones.editor.offsetPin')}
          </span>
        </div>
        {offsetPinEnabled ? (
          <div className="space-y-1">
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              <span className="inline-block w-2.5 h-2.5 rounded-full bg-blue-400 mr-1 relative top-px" />
              <strong>{t('privacyZones.editor.pin')}</strong> = {t('privacyZones.editor.pinDescription')}
            </p>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              <span className="inline-block w-2.5 h-2.5 rounded-full bg-orange-400 mr-1 relative top-px" />
              <strong>{t('privacyZones.editor.zone')}</strong> = {t('privacyZones.editor.zoneDescription')}
            </p>
            {!pinInsideZone && (
              <p className="text-xs text-amber-600 dark:text-amber-400">{t('privacyZones.editor.pinOutside')}</p>
            )}
            <p className="text-xs text-neutral-400 tabular-nums">
              Pin: {pinLat.toFixed(5)}, {pinLng.toFixed(5)}
            </p>
          </div>
        ) : (
          <p className="text-xs text-neutral-400 dark:text-neutral-500">
            {t('privacyZones.editor.offsetPinDisabledHint')}
          </p>
        )}
      </div>

      {/* Color picker */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          {t('privacyZones.editor.zoneColor')}
        </label>
        <ColorPicker value={color} onChange={setColor} />
      </div>

      {/* Coordinates (circle mode only, no offset) */}
      {zoneMode === 'circle' && !offsetPinEnabled && (
        <div className="text-xs text-neutral-400 tabular-nums">
          {lat.toFixed(5)}, {lng.toFixed(5)}
        </div>
      )}

      {/* Actions */}
      <div className="flex items-center gap-3">
        <button
          onClick={handleSave}
          disabled={!canSave || isSaving}
          className="bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed text-white rounded-lg px-4 py-2 text-sm font-medium transition-colors"
        >
          {isSaving ? t('common.saving') : t('common.save')}
        </button>
        <button
          onClick={onClose}
          className="text-sm text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 transition-colors cursor-pointer"
        >
          {t('common.cancel')}
        </button>
      </div>
    </div>
  )
}
