import { type RefObject, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { type Map as MapLibreMap, ScaleControl } from '@/lib/maplibre'
import { formatMapCoordinates, normalizeMapCoordinates } from '@/lib/mapCoordinates'
import { useUser } from '@/providers/UserProvider'
import { MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'

const widestCoordinates = formatMapCoordinates({ lat: -MAX_LATITUDE, lng: -MAX_LONGITUDE })

interface Props {
  map: MapLibreMap | null
  menuOpen: boolean
  mouseCoordinatesEnabled: boolean
  mapScaleRef: RefObject<HTMLDivElement | null>
  mouseCoordinatesRef: RefObject<HTMLDivElement | null>
  readoutLeftPx: number
  showMapScale: boolean
  showMouseCoordinates: boolean
}

function useMouseCoordinates(map: MapLibreMap | null, enabled: boolean) {
  const [coordinates, setCoordinates] = useState('')

  useEffect(() => {
    setCoordinates('')
    if (!map || !enabled) return
    const canvas = map.getCanvas()
    let mousePosition: { x: number; y: number } | null = null

    function clear() {
      mousePosition = null
      setCoordinates('')
    }

    function update() {
      if (!mousePosition || !map) return
      const rect = canvas.getBoundingClientRect()
      const x = mousePosition.x - rect.left
      const y = mousePosition.y - rect.top
      if (x < 0 || y < 0 || x >= rect.width || y >= rect.height) {
        clear()
        return
      }
      const point = normalizeMapCoordinates(map.unproject([x, y]))
      setCoordinates(point ? formatMapCoordinates(point) : '')
    }

    function record(event: PointerEvent) {
      if (event.pointerType !== 'mouse') {
        clear()
        return
      }
      mousePosition = { x: event.clientX, y: event.clientY }
      update()
    }

    function clearForTouch(event: PointerEvent) {
      if (event.pointerType !== 'mouse') clear()
    }

    canvas.addEventListener('pointermove', record)
    canvas.addEventListener('pointerleave', clear)
    canvas.addEventListener('pointercancel', clear)
    window.addEventListener('pointerdown', clearForTouch, true)
    window.addEventListener('blur', clear)
    map.on('move', update)
    map.on('resize', update)
    map.on('projectiontransition', update)
    return () => {
      canvas.removeEventListener('pointermove', record)
      canvas.removeEventListener('pointerleave', clear)
      canvas.removeEventListener('pointercancel', clear)
      window.removeEventListener('pointerdown', clearForTouch, true)
      window.removeEventListener('blur', clear)
      map.off('move', update)
      map.off('resize', update)
      map.off('projectiontransition', update)
    }
  }, [map, enabled])

  return enabled ? coordinates : ''
}

export function MapBottomReadout({
  map,
  menuOpen,
  mouseCoordinatesEnabled,
  mapScaleRef,
  mouseCoordinatesRef,
  readoutLeftPx,
  showMapScale,
  showMouseCoordinates,
}: Props) {
  const { t } = useTranslation()
  const { units } = useUser()
  const scaleHost = useRef<HTMLDivElement>(null)
  const coordinates = useMouseCoordinates(map, mouseCoordinatesEnabled && !menuOpen)
  const scaleLabel = t('map.locationMenu.mapScale')

  useEffect(() => {
    const host = scaleHost.current
    if (!map || !host) return
    // Host the library control in the same row as the readout and the map buttons.
    const scale = new ScaleControl({ maxWidth: 100, unit: units })
    host.appendChild(scale.onAdd(map))
    // A resize can occur during a move, when the library emits resize only.
    const resize = () => scale.setUnit(units)
    map.on('resize', resize)
    return () => {
      map.off('resize', resize)
      scale.onRemove()
    }
  }, [map, units])

  return (
    <div
      className="pointer-events-none absolute bottom-[var(--map-controls-bottom,1rem)] z-[9] flex w-max items-end gap-2"
      style={{ left: readoutLeftPx }}
    >
      <div
        ref={mapScaleRef}
        role="region"
        aria-label={scaleLabel}
        title={scaleLabel}
        className={`w-[100px] ${showMapScale && map ? '' : 'invisible'}`}
      >
        <div
          ref={scaleHost}
          className="flex items-end [&>.maplibregl-ctrl-scale]:rounded-t-sm [&>.maplibregl-ctrl-scale]:border-current [&>.maplibregl-ctrl-scale]:bg-white/90 [&>.maplibregl-ctrl-scale]:text-neutral-700 dark:[&>.maplibregl-ctrl-scale]:bg-neutral-800/90 dark:[&>.maplibregl-ctrl-scale]:text-neutral-200"
        />
      </div>
      <div ref={mouseCoordinatesRef} className="relative whitespace-nowrap px-2 py-1 text-xs tabular-nums">
        <span className="invisible" aria-hidden="true">
          {widestCoordinates}
        </span>
        {showMouseCoordinates && coordinates && (
          <span
            title={t('map.locationMenu.mouseCoordinates')}
            className="absolute inset-0 flex items-center justify-center rounded bg-white/90 text-neutral-700 shadow-sm dark:bg-neutral-800/90 dark:text-neutral-200"
          >
            {coordinates}
          </span>
        )}
      </div>
    </div>
  )
}
