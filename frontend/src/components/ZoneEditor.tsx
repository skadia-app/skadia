/**
 * ZoneEditor — universal circle/polygon zone drawing on a MapLibre map.
 *
 * Handles:
 *  - Circle mode: click to place center, drag marker, radius slider + number input
 *  - Polygon mode: click to add vertices, double-click or button to close,
 *                  draggable vertex markers after closing
 *  - Holes: after main polygon is closed, the add-cutout action switches to
 *           hole-drawing mode; additional rings stored in polygon.coordinates[1+]
 *  - Optional pin marker (showPin=true) that must stay within the zone
 *
 * Used by: privacy zones, location tags, automation rules, …
 */

import { useRef, useEffect, useState, useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { setMapEditorCursor } from '@/lib/mapEditorCursor'
import { clampToCircle, pointInPolygon, centroid } from '@/lib/geoUtils'
import { useZoneEditorMap } from '@/hooks/useZoneEditorMap'
import { useCommittedRef } from '@/hooks/useCommittedRef'
import {
  addZoneShapeLayers,
  addHolePreviewDrawing,
  closeDrawingRing,
  createZonePinMarker,
  fitDrawingBounds,
  nearFirstVertex,
  replaceVertexMarkers,
  restoreZoneDrawing,
  setCircleDrawing,
  setRingDrawing,
  setZoneDrawingMode,
} from '@/lib/zoneMapDrawing'
import { elevationFromDisplayValue, elevationInputUnit, elevationToDisplayValue } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

// ── Types ─────────────────────────────────────────────────────────────────────

export interface ZoneData {
  mode: 'circle' | 'polygon'
  /** [lng, lat] */
  center?: [number, number]
  radiusM?: number
  polygon?: { type: 'Polygon'; coordinates: number[][][] }
  /** [lng, lat] — only relevant when showPin=true */
  pinPosition?: [number, number]
}

export interface ZoneEditorProps {
  value: ZoneData
  onChange: (zone: ZoneData) => void
  /** Minimum radius in metres (default: 50) */
  minRadiusM?: number
  /** Maximum radius in metres (default: 50000) */
  maxRadiusM?: number
  /** Show a separate, draggable pin inside the zone (default: false) */
  showPin?: boolean
  /** Enable hole (cut-out) drawing after outer polygon is closed (default: false) */
  enableHoles?: boolean
  /** Hides the internal circle/polygon toggle when the mode is controlled externally */
  hideModeSwitcher?: boolean
  className?: string
  /** MapLibre style URL or style object; defaults to OSM raster */
  mapStyle?: string
}

// ── Component ─────────────────────────────────────────────────────────────────

const DEFAULT_CENTER: [number, number] = [10.45, 51.16] // Germany
const DEFAULT_RADIUS = 200

type DrawingMode = 'idle' | 'hole'

function radiusToInputValue(meters: number, units: 'metric' | 'imperial'): number {
  return Math.round(elevationToDisplayValue(meters, units))
}

export default function ZoneEditor({
  value,
  onChange,
  minRadiusM = 50,
  maxRadiusM = 50000,
  showPin = false,
  enableHoles = false,
  hideModeSwitcher = false,
  className,
  mapStyle,
}: ZoneEditorProps) {
  const { t } = useTranslation()
  const { options: unitOptions, formatDistanceCompact } = useUnitFormatters()
  // ── Derive initial state from `value` ──────────────────────────────────────
  const initialMode = value.mode ?? 'circle'
  const initialCenter = value.center ?? DEFAULT_CENTER
  const initialRadius = value.radiusM ?? DEFAULT_RADIUS
  // Outer ring: coordinates[0] (without closing point)
  const initialPolygonPoints: [number, number][] = value.polygon?.coordinates[0]
    ? (value.polygon.coordinates[0].slice(0, -1) as [number, number][])
    : []
  const initialPolygonClosed = initialPolygonPoints.length >= 3
  // Holes: coordinates[1..N] (each without closing point)
  const initialHoles: [number, number][][] =
    value.polygon?.coordinates.slice(1).map(ring => ring.slice(0, -1) as [number, number][]) ?? []

  // ── State ──────────────────────────────────────────────────────────────────
  const [internalMode, setMode] = useState<'circle' | 'polygon'>(initialMode)
  const mode = hideModeSwitcher ? value.mode : internalMode
  const [center, setCenter] = useState<[number, number]>(initialCenter)
  const [radiusM, setRadiusM] = useState(initialRadius)
  const [radiusInput, setRadiusInput] = useState(String(radiusToInputValue(initialRadius, unitOptions.units)))
  const [polygonPoints, setPolygonPoints] = useState<[number, number][]>(initialPolygonPoints)
  const [polygonClosed, setPolygonClosed] = useState(initialPolygonClosed)
  const [pinPos, setPinPos] = useState<[number, number] | undefined>(value.pinPosition)

  // Holes state
  const [holes, setHoles] = useState<[number, number][][]>(initialHoles)
  const [drawingMode, setDrawingMode] = useState<DrawingMode>('idle')
  const [currentHolePoints, setCurrentHolePoints] = useState<[number, number][]>([])

  // ── Refs (stable across renders, read inside MapLibre handlers) ───────────
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const centerMarkerRef = useRef<maplibregl.Marker | null>(null)
  const pinMarkerRef = useRef<maplibregl.Marker | null>(null)
  const polyMarkersRef = useRef<maplibregl.Marker[]>([])
  const holeMarkersRef = useRef<maplibregl.Marker[][]>([]) // per-hole vertex markers
  const isDraggingVertexRef = useRef(false)
  const isDraggingHoleRef = useRef(false)

  // These refs let MapLibre event handlers (registered once on mount) read
  // the latest React state without re-registering.
  const modeRef = useCommittedRef(mode, initialMode)
  const centerRef = useCommittedRef(center, initialCenter)
  const radiusRef = useCommittedRef(radiusM, initialRadius)
  const polygonClosedRef = useCommittedRef(polygonClosed, initialPolygonClosed)
  const polygonPointsRef = useCommittedRef(polygonPoints, initialPolygonPoints)
  const pinPosRef = useCommittedRef(pinPos, value.pinPosition)
  const drawingModeRef = useCommittedRef<DrawingMode>(drawingMode, 'idle')
  const currentHolePointsRef = useCommittedRef(currentHolePoints, [])
  const holesRef = useCommittedRef(holes, initialHoles)

  useEffect(() => {
    setRadiusInput(String(radiusToInputValue(radiusM, unitOptions.units)))
  }, [radiusM, unitOptions.units])

  // ── Build full polygon coordinates (outer ring + holes) ────────────────────
  function buildFullCoords(outerPts: [number, number][], holeList: [number, number][][]): number[][][] {
    return [closeDrawingRing(outerPts), ...holeList.map(closeDrawingRing)]
  }

  // ── Emit onChange whenever the zone data changes ───────────────────────────
  useEffect(() => {
    if (mode === 'circle') {
      onChange({
        mode: 'circle',
        center,
        radiusM,
        pinPosition: showPin ? pinPos : undefined,
      })
    } else {
      if (polygonClosed && polygonPoints.length >= 3) {
        const coords = buildFullCoords(polygonPoints, holes)
        onChange({
          mode: 'polygon',
          polygon: { type: 'Polygon', coordinates: coords },
          pinPosition: showPin ? pinPos : undefined,
        })
      } else {
        onChange({
          mode: 'polygon',
          pinPosition: showPin ? pinPos : undefined,
        })
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mode, center, radiusM, polygonPoints, polygonClosed, pinPos, showPin, holes])

  // ── Map layer helpers ──────────────────────────────────────────────────────

  const updateCircleLayer = useCallback((map: maplibregl.Map, c: [number, number], r: number) => {
    setCircleDrawing(map, 'ze-circle', c, r)
  }, [])

  const updatePolygonLayer = useCallback(
    (map: maplibregl.Map, points: [number, number][], closed: boolean, holeList: [number, number][][]) => {
      setRingDrawing(map, 'ze-polygon', points, closed && points.length >= 3, holeList)
    },
    [],
  )

  const updateHolePreviewLayer = useCallback((map: maplibregl.Map, points: [number, number][], closed: boolean) => {
    setRingDrawing(map, 'ze-hole-preview', points, closed && points.length >= 3)
  }, [])

  const updateVertexMarkers = useCallback((map: maplibregl.Map, points: [number, number][]) => {
    polyMarkersRef.current = replaceVertexMarkers(map, polyMarkersRef.current, points, {
      color: '#F97316',
      size: 10,
      cursor: 'grab',
      onDragStart: () => {
        isDraggingVertexRef.current = true
      },
      onDrag: (idx, position) => {
        const updated = [...polygonPointsRef.current]
        updated[idx] = position
        polygonPointsRef.current = updated
        if (map.isStyleLoaded()) updatePolygonLayer(map, updated, polygonClosedRef.current, holesRef.current)
      },
      onDragEnd: () => {
        isDraggingVertexRef.current = false
        setPolygonPoints([...polygonPointsRef.current])
      },
    })
  }, [])

  const updateAllHoleMarkers = useCallback(
    (map: maplibregl.Map, holeList: [number, number][][]) => {
      holeMarkersRef.current.forEach(group => group.forEach(marker => marker.remove()))
      holeMarkersRef.current = holeList.map((points, holeIdx) =>
        replaceVertexMarkers(map, [], points, {
          color: '#60A5FA',
          size: 8,
          cursor: 'grab',
          onDragStart: () => {
            isDraggingHoleRef.current = true
          },
          onDrag: (vtxIdx, position) => {
            const updated = holesRef.current.map(h => [...h]) as [number, number][][]
            updated[holeIdx][vtxIdx] = position
            holesRef.current = updated
            if (map.isStyleLoaded())
              updatePolygonLayer(map, polygonPointsRef.current, polygonClosedRef.current, updated)
          },
          onDragEnd: () => {
            isDraggingHoleRef.current = false
            setHoles([...holesRef.current])
          },
        }),
      )
    },
    [updatePolygonLayer],
  )

  /** Place or move the center marker; create it if it doesn't exist yet */
  const syncCenterMarker = useCallback(
    (map: maplibregl.Map, lngLat: [number, number]) => {
      if (centerMarkerRef.current) {
        centerMarkerRef.current.setLngLat(lngLat)
      } else {
        const marker = new maplibregl.Marker({ color: '#F97316', draggable: true }).setLngLat(lngLat).addTo(map)
        marker.on('dragend', () => {
          const pos = marker.getLngLat()
          const newCenter: [number, number] = [pos.lng, pos.lat]
          setCenter(newCenter)
          centerRef.current = newCenter
          updateCircleLayer(map, newCenter, radiusRef.current)
          // Clamp pin if needed
          if (showPin && pinPosRef.current) {
            const clamped = clampToCircle(pinPosRef.current, newCenter, radiusRef.current)
            setPinPos(clamped)
            pinPosRef.current = clamped
            pinMarkerRef.current?.setLngLat(clamped)
          }
        })
        centerMarkerRef.current = marker
      }
    },
    [showPin, updateCircleLayer],
  )

  /** Place or move the pin marker */
  const syncPinMarker = useCallback((map: maplibregl.Map, lngLat: [number, number]) => {
    if (pinMarkerRef.current) {
      pinMarkerRef.current.setLngLat(lngLat)
    } else {
      const marker = createZonePinMarker(map, lngLat)
      marker.on('dragend', () => {
        const pos = marker.getLngLat()
        let newPin: [number, number] = [pos.lng, pos.lat]
        if (modeRef.current === 'circle' && centerRef.current) {
          newPin = clampToCircle(newPin, centerRef.current, radiusRef.current)
        } else if (modeRef.current === 'polygon' && polygonPointsRef.current.length >= 3) {
          if (!pointInPolygon(newPin, polygonPointsRef.current)) {
            newPin = centroid(polygonPointsRef.current)
          }
        }
        setPinPos(newPin)
        pinPosRef.current = newPin
        marker.setLngLat(newPin)
      })
      pinMarkerRef.current = marker
    }
  }, [])

  // ── Map initialisation ────────────────────────────────────────────────────

  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const effectiveStyle = mapStyle ?? resolvedStyle
  const effectiveStyleKey = mapStyle ? '__prop_style__' : resolvedStyleKey
  useZoneEditorMap({
    containerRef: mapContainerRef,
    mapRef,
    style: effectiveStyle,
    styleKey: effectiveStyleKey,
    center: initialCenter,
    zoom: initialPolygonClosed || value.center ? 13 : 6,
    cursorScope: 'ze',
    isDrawing: () => modeRef.current === 'polygon' && (drawingModeRef.current === 'hole' || !polygonClosedRef.current),
    attach: map => {
      restoreZoneDrawing(map, first => {
        addZoneShapeLayers(map, 'ze', modeRef.current, centerRef.current, radiusRef.current, '#F97316', 0.7, true)
        addHolePreviewDrawing(map, modeRef.current)

        // ── Restore current editing state ────────────────────────────────────
        if (modeRef.current === 'circle') {
          if (first && value.center) {
            syncCenterMarker(map, value.center)
          }
          updateCircleLayer(map, centerRef.current, radiusRef.current)
        }

        if (modeRef.current === 'polygon' && polygonPointsRef.current.length > 0) {
          updatePolygonLayer(map, polygonPointsRef.current, polygonClosedRef.current, holesRef.current)
          if (currentHolePointsRef.current.length > 0) {
            updateHolePreviewLayer(map, currentHolePointsRef.current, false)
          }
          if (first && polygonPointsRef.current.length >= 3) {
            updateVertexMarkers(map, polygonPointsRef.current)
            updateAllHoleMarkers(map, holesRef.current)
            fitDrawingBounds(map, polygonPointsRef.current)
          }
        }

        if (first && showPin && value.pinPosition) {
          syncPinMarker(map, value.pinPosition)
        }
      })

      // ── Click handler ──────────────────────────────────────────────────────
      map.on('click', e => {
        const lngLat: [number, number] = [e.lngLat.lng, e.lngLat.lat]

        if (modeRef.current === 'circle') {
          setCenter(lngLat)
          centerRef.current = lngLat
          syncCenterMarker(map, lngLat)
          updateCircleLayer(map, lngLat, radiusRef.current)
          if (showPin && !pinPosRef.current) {
            setPinPos(lngLat)
            pinPosRef.current = lngLat
            syncPinMarker(map, lngLat)
          }
        } else if (drawingModeRef.current === 'hole') {
          // Hole drawing mode
          setCurrentHolePoints(prev => {
            const updated = [...prev, lngLat]
            currentHolePointsRef.current = updated
            if (map.isStyleLoaded()) {
              updateHolePreviewLayer(map, updated, false)
            }
            return updated
          })
        } else {
          // Polygon outer ring mode — only add vertices if not yet closed
          if (polygonClosedRef.current) return
          const pts = polygonPointsRef.current
          // Click near the first point with at least three points to close the polygon.
          if (nearFirstVertex(map, pts, lngLat)) {
            polygonClosedRef.current = true
            setPolygonClosed(true)
            if (map.isStyleLoaded()) {
              updatePolygonLayer(map, pts, true, holesRef.current)
              updateVertexMarkers(map, pts)
            }
            if (showPin && !pinPosRef.current) {
              const c = centroid(pts)
              setPinPos(c)
              pinPosRef.current = c
              syncPinMarker(map, c)
            }
            return
          }
          setPolygonPoints(prev => {
            const updated = [...prev, lngLat]
            polygonPointsRef.current = updated
            if (map.isStyleLoaded()) {
              updatePolygonLayer(map, updated, false, holesRef.current)
              updateVertexMarkers(map, updated)
            }
            return updated
          })
        }
      })

      // ── Double-click closes polygon or hole ────────────────────────────────
      map.on('dblclick', e => {
        e.preventDefault()
        if (modeRef.current !== 'polygon') return

        if (drawingModeRef.current === 'hole') {
          // Close hole
          const pts = currentHolePointsRef.current
          if (pts.length < 3) return
          const newHoles = [...holesRef.current, pts]
          setHoles(newHoles)
          holesRef.current = newHoles
          setCurrentHolePoints([])
          currentHolePointsRef.current = []
          setDrawingMode('idle')
          drawingModeRef.current = 'idle'
          if (map.isStyleLoaded()) {
            updateHolePreviewLayer(map, [], false)
            updatePolygonLayer(map, polygonPointsRef.current, polygonClosedRef.current, newHoles)
            updateAllHoleMarkers(map, newHoles)
          }
          setMapEditorCursor(mapContainerRef.current!, 'ze', '')
          return
        }

        if (polygonClosedRef.current) return
        setPolygonPoints(prev => {
          if (prev.length < 3) return prev
          polygonClosedRef.current = true
          setPolygonClosed(true)
          if (map.isStyleLoaded()) {
            updatePolygonLayer(map, prev, true, holesRef.current)
            updateVertexMarkers(map, prev)
          }
          if (showPin && !pinPosRef.current) {
            const c = centroid(prev)
            setPinPos(c)
            pinPosRef.current = c
            syncPinMarker(map, c)
          }
          return prev
        })
      })

      return () => {
        centerMarkerRef.current = null
        pinMarkerRef.current = null
        polyMarkersRef.current = []
        holeMarkersRef.current = []
      }
    },
  })

  // ── Mode switch effect ─────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    const apply = () => {
      setZoneDrawingMode(map, 'ze', mode, ['ze-hole-preview-fill', 'ze-hole-preview-line'])

      if (mode === 'circle') {
        // Remove vertex markers, restore circle state
        polyMarkersRef.current.forEach(m => m.remove())
        polyMarkersRef.current = []
        holeMarkersRef.current.forEach(g => g.forEach(m => m.remove()))
        holeMarkersRef.current = []
        if (centerRef.current) {
          syncCenterMarker(map, centerRef.current)
          updateCircleLayer(map, centerRef.current, radiusRef.current)
        }
      } else {
        // Remove circle center marker
        centerMarkerRef.current?.remove()
        centerMarkerRef.current = null
        updatePolygonLayer(map, polygonPointsRef.current, polygonClosedRef.current, holesRef.current)
        updateVertexMarkers(map, polygonPointsRef.current)
        updateAllHoleMarkers(map, holesRef.current)
      }

      // Resume the cursor for either an unfinished outer ring or cutout.
      if (mode === 'polygon' && (!polygonClosedRef.current || drawingModeRef.current === 'hole')) {
        setMapEditorCursor(mapContainerRef.current!, 'ze', 'crosshair')
      } else {
        setMapEditorCursor(mapContainerRef.current!, 'ze', '')
      }
    }

    if (map.isStyleLoaded()) apply()
    else map.once('style.load', apply)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mode])

  // ── Radius change effect ───────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || mode !== 'circle' || !centerRef.current) return
    const apply = () => updateCircleLayer(map, centerRef.current!, radiusM)
    if (map.isStyleLoaded()) apply()
    else map.once('style.load', apply)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [radiusM])

  // ── Polygon points effect (vertex drag) ────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || mode !== 'polygon') return
    const apply = () => {
      updatePolygonLayer(map, polygonPoints, polygonClosed, holes)
      if (polygonClosed && !isDraggingVertexRef.current) updateVertexMarkers(map, polygonPoints)
    }
    if (map.isStyleLoaded()) apply()
    else map.once('style.load', apply)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [polygonPoints, polygonClosed])

  // ── Holes effect ───────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || mode !== 'polygon' || !polygonClosed) return
    const apply = () => {
      updatePolygonLayer(map, polygonPoints, polygonClosed, holes)
      if (!isDraggingHoleRef.current) updateAllHoleMarkers(map, holes)
    }
    if (map.isStyleLoaded()) apply()
    else map.once('style.load', apply)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [holes])

  // ── Update cursor class when drawing mode changes ───────────────────────────
  useEffect(() => {
    const el = mapContainerRef.current
    if (!el) return
    const drawing = mode === 'polygon' && (drawingMode === 'hole' || !polygonClosed)
    setMapEditorCursor(el, 'ze', drawing ? 'crosshair' : '')
  }, [mode, polygonClosed, drawingMode])

  // ── UI action handlers ─────────────────────────────────────────────────────

  function handleClosePolygon() {
    if (polygonPoints.length < 3 || polygonClosed) return
    setPolygonClosed(true)
    polygonClosedRef.current = true
    const map = mapRef.current
    if (map?.isStyleLoaded()) {
      updatePolygonLayer(map, polygonPoints, true, holes)
      updateVertexMarkers(map, polygonPoints)
    }
    if (showPin && !pinPos) {
      const c = centroid(polygonPoints)
      setPinPos(c)
      pinPosRef.current = c
      if (map?.isStyleLoaded()) syncPinMarker(map, c)
    }
    setMapEditorCursor(mapContainerRef.current!, 'ze', '')
  }

  function handleResetPolygon() {
    setPolygonPoints([])
    setPolygonClosed(false)
    polygonClosedRef.current = false
    polygonPointsRef.current = []
    setHoles([])
    holesRef.current = []
    setCurrentHolePoints([])
    currentHolePointsRef.current = []
    setDrawingMode('idle')
    drawingModeRef.current = 'idle'
    const map = mapRef.current
    if (map?.isStyleLoaded()) {
      updatePolygonLayer(map, [], false, [])
      updateHolePreviewLayer(map, [], false)
      polyMarkersRef.current.forEach(m => m.remove())
      polyMarkersRef.current = []
      holeMarkersRef.current.forEach(g => g.forEach(m => m.remove()))
      holeMarkersRef.current = []
    }
    if (map) {
      setMapEditorCursor(mapContainerRef.current!, 'ze', 'crosshair')
    }
  }

  function handleStartHole() {
    setDrawingMode('hole')
    drawingModeRef.current = 'hole'
    setCurrentHolePoints([])
    currentHolePointsRef.current = []
    const map = mapRef.current
    if (map) setMapEditorCursor(mapContainerRef.current!, 'ze', 'crosshair')
  }

  function handleCloseHole() {
    if (currentHolePoints.length < 3) return
    const map = mapRef.current
    const newHoles = [...holes, currentHolePoints]
    setHoles(newHoles)
    holesRef.current = newHoles
    setCurrentHolePoints([])
    currentHolePointsRef.current = []
    setDrawingMode('idle')
    drawingModeRef.current = 'idle'
    if (map?.isStyleLoaded()) {
      updateHolePreviewLayer(map, [], false)
      updatePolygonLayer(map, polygonPoints, polygonClosed, newHoles)
      updateAllHoleMarkers(map, newHoles)
    }
    if (map) setMapEditorCursor(mapContainerRef.current!, 'ze', '')
  }

  function handleCancelHole() {
    setDrawingMode('idle')
    drawingModeRef.current = 'idle'
    setCurrentHolePoints([])
    currentHolePointsRef.current = []
    const map = mapRef.current
    if (map?.isStyleLoaded()) updateHolePreviewLayer(map, [], false)
    if (map) setMapEditorCursor(mapContainerRef.current!, 'ze', '')
  }

  function handleRemoveHole(holeIdx: number) {
    const newHoles = holes.filter((_, i) => i !== holeIdx)
    setHoles(newHoles)
    holesRef.current = newHoles
    const map = mapRef.current
    if (map?.isStyleLoaded()) {
      updatePolygonLayer(map, polygonPoints, polygonClosed, newHoles)
      updateAllHoleMarkers(map, newHoles)
    }
  }

  function handleRadiusInputBlur() {
    const parsed = parseInt(radiusInput, 10)
    if (!isNaN(parsed)) {
      const meters = elevationFromDisplayValue(parsed, unitOptions.units)
      const clamped = Math.max(minRadiusM, Math.min(maxRadiusM, meters))
      setRadiusM(clamped)
      setRadiusInput(String(radiusToInputValue(clamped, unitOptions.units)))
    } else {
      setRadiusInput(String(radiusToInputValue(radiusM, unitOptions.units)))
    }
  }

  function handleRadiusInputKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
    if (e.key === 'Enter') e.currentTarget.blur()
  }

  // ── Render ─────────────────────────────────────────────────────────────────

  const canClosePolygon = polygonPoints.length >= 3 && !polygonClosed
  const canAddHole = enableHoles && polygonClosed && drawingMode === 'idle'
  const isDrawingHole = drawingMode === 'hole'
  const radiusUnit = elevationInputUnit(unitOptions.units)

  return (
    <div className={`space-y-4 ${className ?? ''}`}>
      {/* Mode toggle, hidden when controlled externally */}
      {!hideModeSwitcher && (
        <div className="flex gap-2">
          {(['circle', 'polygon'] as const).map(m => (
            <button
              key={m}
              type="button"
              onClick={() => setMode(m)}
              className={`flex-1 px-4 py-2 rounded-lg text-sm font-medium cursor-pointer transition-colors border ${
                mode === m
                  ? 'bg-accent-DEFAULT border-accent-DEFAULT text-white'
                  : 'border-neutral-300 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800'
              }`}
            >
              {m === 'circle' ? t('zoneEditor.circle') : t('zoneEditor.polygon')}
            </button>
          ))}
        </div>
      )}

      {/* Map */}
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
        <div ref={mapContainerRef} className="h-[380px] w-full" />
      </div>

      {/* Instruction text */}
      <p className="text-sm text-neutral-500 dark:text-neutral-400">
        {mode === 'circle'
          ? t('zoneEditor.circleHint')
          : isDrawingHole
            ? t('zoneEditor.drawingHoleHint', { count: currentHolePoints.length })
            : polygonClosed
              ? t('zoneEditor.polygonDone')
              : polygonPoints.length < 3
                ? t('zoneEditor.addVerticesHint', { count: polygonPoints.length })
                : t('zoneEditor.closePolygonHint', { count: polygonPoints.length })}
      </p>

      {/* Polygon controls */}
      {mode === 'polygon' && (
        <div className="flex flex-wrap gap-2 items-center">
          {!polygonClosed && (
            <>
              <button
                type="button"
                onClick={handleClosePolygon}
                disabled={!canClosePolygon}
                className="px-3 py-1.5 rounded-lg text-sm font-medium border border-neutral-300 dark:border-neutral-700
                  text-neutral-700 dark:text-neutral-300 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed
                  hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors"
              >
                {t('zoneEditor.closePolygon')}
              </button>
              <button
                type="button"
                onClick={handleResetPolygon}
                disabled={polygonPoints.length === 0}
                className="px-3 py-1.5 rounded-lg text-sm font-medium border border-red-200 dark:border-red-900
                  text-red-600 dark:text-red-400 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed
                  hover:bg-red-50 dark:hover:bg-red-950 transition-colors"
              >
                {t('zoneEditor.reset')}
              </button>
            </>
          )}

          {/* Hole controls when outer polygon is closed */}
          {polygonClosed && enableHoles && (
            <>
              {isDrawingHole ? (
                <>
                  <button
                    type="button"
                    onClick={handleCloseHole}
                    disabled={currentHolePoints.length < 3}
                    className="px-3 py-1.5 rounded-lg text-sm font-medium border border-blue-300 dark:border-blue-700
                      text-blue-700 dark:text-blue-300 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed
                      hover:bg-blue-50 dark:hover:bg-blue-950 transition-colors"
                  >
                    {t('zoneEditor.closeHole')}
                  </button>
                  <button
                    type="button"
                    onClick={handleCancelHole}
                    className="px-3 py-1.5 rounded-lg text-sm font-medium border border-neutral-300 dark:border-neutral-700
                      text-neutral-600 dark:text-neutral-400
                      hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
                  >
                    {t('common.cancel')}
                  </button>
                  <span className="text-xs text-blue-500 dark:text-blue-400">
                    {t('zoneEditor.pointCount', { count: currentHolePoints.length })}
                  </span>
                </>
              ) : (
                <button
                  type="button"
                  onClick={handleStartHole}
                  disabled={!canAddHole}
                  className="px-3 py-1.5 rounded-lg text-sm font-medium border border-blue-200 dark:border-blue-800
                    text-blue-600 dark:text-blue-400 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed
                    hover:bg-blue-50 dark:hover:bg-blue-950 transition-colors"
                >
                  {t('zoneEditor.addHole')}
                </button>
              )}
            </>
          )}

          {polygonClosed && (
            <button
              type="button"
              onClick={handleResetPolygon}
              className="ml-auto px-3 py-1.5 rounded-lg text-sm font-medium border border-red-200 dark:border-red-900
                text-red-600 dark:text-red-400
                hover:bg-red-50 dark:hover:bg-red-950 transition-colors cursor-pointer"
            >
              {t('zoneEditor.reset')}
            </button>
          )}

          {!isDrawingHole && (
            <span className="ml-auto text-sm text-neutral-400 tabular-nums">
              {t('zoneEditor.vertexCount', { count: polygonPoints.length })}
              {holes.length > 0 && t('zoneEditor.holeCountSuffix', { count: holes.length })}
            </span>
          )}
        </div>
      )}

      {/* Hole list (remove individual holes) */}
      {mode === 'polygon' && enableHoles && holes.length > 0 && (
        <div className="space-y-1">
          {holes.map((hole, idx) => (
            <div key={idx} className="flex items-center gap-2 text-xs text-neutral-500 dark:text-neutral-400">
              <span className="w-2 h-2 rounded-full bg-blue-400 flex-shrink-0" />
              <span>{t('zoneEditor.holeItem', { index: idx + 1, count: hole.length })}</span>
              <button
                type="button"
                onClick={() => handleRemoveHole(idx)}
                className="ml-auto text-neutral-400 hover:text-red-500 cursor-pointer transition-colors"
                title={t('zoneEditor.removeHole')}
              >
                <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                  <path
                    fillRule="evenodd"
                    d="M4.293 4.293a1 1 0 011.414 0L10 8.586l4.293-4.293a1 1 0 111.414 1.414L11.414 10l4.293 4.293a1 1 0 01-1.414 1.414L10 11.414l-4.293 4.293a1 1 0 01-1.414-1.414L8.586 10 4.293 5.707a1 1 0 010-1.414z"
                    clipRule="evenodd"
                  />
                </svg>
              </button>
            </div>
          ))}
        </div>
      )}

      {/* Circle radius */}
      {mode === 'circle' && (
        <div className="space-y-2">
          <div className="flex items-center justify-between">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('zoneEditor.radius')}
            </label>
            <div className="flex items-center gap-1.5">
              <input
                type="number"
                value={radiusInput}
                min={radiusToInputValue(minRadiusM, unitOptions.units)}
                max={radiusToInputValue(maxRadiusM, unitOptions.units)}
                onChange={e => setRadiusInput(e.target.value)}
                onBlur={handleRadiusInputBlur}
                onKeyDown={handleRadiusInputKeyDown}
                className="w-24 text-right border border-neutral-300 dark:border-neutral-700 rounded px-2 py-0.5
                  text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100
                  focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent tabular-nums"
              />
              <span className="text-sm text-neutral-500">{radiusUnit}</span>
              <span className="text-sm text-neutral-400 tabular-nums ml-1">({formatDistanceCompact(radiusM)})</span>
            </div>
          </div>
          <input
            type="range"
            min={minRadiusM}
            max={maxRadiusM}
            step={radiusM < 1000 ? 50 : 500}
            value={radiusM}
            onChange={e => {
              const v = Number(e.target.value)
              setRadiusM(v)
              setRadiusInput(String(radiusToInputValue(v, unitOptions.units)))
            }}
            className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700
              accent-accent-DEFAULT cursor-pointer"
          />
          <div className="flex justify-between text-xs text-neutral-400">
            <span>{formatDistanceCompact(minRadiusM)}</span>
            <span>{formatDistanceCompact(maxRadiusM)}</span>
          </div>
        </div>
      )}

      {/* Pin info when showPin */}
      {showPin && (
        <p className="text-xs text-neutral-400 dark:text-neutral-500">
          {pinPos
            ? t('zoneEditor.pinCoordinates', {
                lat: pinPos[1].toFixed(5),
                lng: pinPos[0].toFixed(5),
              })
            : t('zoneEditor.pinAfterCenter')}
        </p>
      )}

      {/* Coordinates readout (circle mode) */}
      {mode === 'circle' && center && (
        <p className="text-xs text-neutral-400 tabular-nums">
          {center[1].toFixed(5)}, {center[0].toFixed(5)}
        </p>
      )}
    </div>
  )
}
