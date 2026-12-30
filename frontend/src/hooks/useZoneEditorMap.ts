import { useEffect, useRef, type RefObject } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { applyMapStyle } from '@/lib/applyMapStyle'
import { setMapEditorCursor } from '@/lib/mapEditorCursor'
import 'maplibre-gl/dist/maplibre-gl.css'

interface Options {
  containerRef: RefObject<HTMLDivElement | null>
  mapRef: RefObject<maplibregl.Map | null>
  style: maplibregl.StyleSpecification | string | null
  styleKey: string | null
  center: [number, number]
  zoom: number
  cursorScope: 'ze' | 'pze'
  isDrawing: () => boolean
  attach: (map: maplibregl.Map) => () => void
}

/** Own the MapLibre lifecycle, style replacement and the visual drawing cursor. */
export function useZoneEditorMap({
  containerRef,
  mapRef,
  style,
  styleKey,
  center,
  zoom,
  cursorScope,
  isDrawing,
  attach,
}: Options) {
  const styleRef = useRef(style)
  const keyRef = useRef(styleKey)
  styleRef.current = style
  keyRef.current = styleKey
  const hasStyle = style !== null
  const appliedKey = useRef<string | null>(null)

  useEffect(() => {
    const container = containerRef.current
    const initStyle = styleRef.current
    if (!container || !initStyle) return
    appliedKey.current = keyRef.current
    const map = new maplibregl.Map({
      container,
      style: initStyle,
      center,
      zoom,
      attributionControl: {},
      transformRequest: mapRequestTransform,
    })
    map.addControl(new maplibregl.NavigationControl(), 'top-right')
    const detach = attach(map)
    mapRef.current = map
    let isMouseDown = false
    const applyCursor = () => {
      if (!isMouseDown) setMapEditorCursor(container, cursorScope, isDrawing() ? 'crosshair' : '')
    }
    const onMousedown = () => {
      isMouseDown = true
      setMapEditorCursor(container, cursorScope, 'grabbing')
    }
    const onMouseup = () => {
      isMouseDown = false
      applyCursor()
    }
    const canvas = map.getCanvas()
    canvas.addEventListener('mousemove', applyCursor)
    canvas.addEventListener('mousedown', onMousedown)
    canvas.addEventListener('mouseup', onMouseup)
    return () => {
      canvas.removeEventListener('mousemove', applyCursor)
      canvas.removeEventListener('mousedown', onMousedown)
      canvas.removeEventListener('mouseup', onMouseup)
      setMapEditorCursor(container, cursorScope, '')
      map.remove()
      mapRef.current = null
      detach()
    }
    // Initial placement and handlers are established once per map. Editors read live state from refs.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasStyle])

  useEffect(() => {
    applyMapStyle(mapRef.current, style, styleKey, appliedKey)
  }, [style, styleKey])
}
