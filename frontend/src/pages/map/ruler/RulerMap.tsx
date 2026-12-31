import { useEffect, useEffectEvent, useLayoutEffect, useMemo, useRef } from 'react'
import { createPortal } from 'react-dom'
import { useAccentColor } from '@/lib/accentColor'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { useNoDoubleTapZoom } from '@/lib/mapClicks'
import { CursorReadout } from './CursorReadout'
import { attachRulerGestures, type RulerGestures } from './rulerGestures'
import { confirmedFeatures, line, marker } from './rulerMapData'
import { attachRulerLayers, updateSelection, updateSource } from './rulerMapLayers'
import type { Point, Selection } from './types'
import './rulerMap.css'

interface Props extends RulerGestures {
  map: MapLibreMap | null
  styleVersion: number
  active: boolean
  cancelGesture?: { current: (() => boolean) | null }
  ring: Point[] | null
  selection: Selection | null
  preview: Point[][]
  highlight: Point[]
  hover: Point | null
  /** Shown beside the mouse pointer while points are placed, inserted or moved. */
  readout: string | null
  pointer: { x: number; y: number } | null
}

export function RulerMap(props: Props) {
  const { map, styleVersion, active, points, legs, ring, selection, placement, preview, highlight, hover, crosshair } =
    props
  const { accent } = useAccentColor()
  const color = accent.shade500
  const visible = styleVersion > 0 && (active || points.length > 0)
  const mapRef = useMemo(() => ({ current: map }), [map])
  useNoDoubleTapZoom(mapRef, active)

  useEffect(() => {
    if (map && visible) return attachRulerLayers(map, color)
  }, [map, styleVersion, visible, color])

  // Keep the expensive route and polygon upload independent of live previews and chart hover.
  useEffect(() => {
    if (visible) updateSource(map, 'ruler-confirmed', confirmedFeatures(points, legs, ring))
  }, [map, styleVersion, visible, color, points, legs, ring])
  useEffect(() => {
    if (visible) updateSelection(map, active ? selection : null)
  }, [map, styleVersion, visible, color, active, selection])
  useEffect(() => {
    if (visible)
      updateSource(map, 'ruler-preview', active && placement ? preview.map(path => line(path, 'preview')) : [])
  }, [map, styleVersion, visible, color, active, placement, preview])
  useEffect(() => {
    if (visible) updateSource(map, 'ruler-range', active && highlight.length > 1 ? [line(highlight, 'range')] : [])
  }, [map, styleVersion, visible, color, active, highlight])
  useEffect(() => {
    if (visible) updateSource(map, 'ruler-hover', active && hover ? [marker(hover)] : [])
  }, [map, styleVersion, visible, color, active, hover])

  const { cancelGesture } = props
  const current = useEffectEvent(() => props)
  const gestures = useRef<ReturnType<typeof attachRulerGestures> | null>(null)
  useLayoutEffect(() => {
    if (!active || !map) return
    const input = attachRulerGestures(map, current)
    gestures.current = input
    if (cancelGesture) cancelGesture.current = input.cancel
    return () => {
      if (cancelGesture) cancelGesture.current = null
      gestures.current = null
      input.detach()
    }
  }, [map, active, cancelGesture])
  const index = placement && placement.kind !== 'append' ? placement.index : null
  useLayoutEffect(() => {
    gestures.current?.sync()
  }, [map, active, points, legs, crosshair, placement?.kind, index])

  const canvas = map?.getCanvas()
  const container = canvas?.parentElement
  if (!canvas || !container || !active) return null
  return (
    <>
      <CursorReadout canvas={canvas} at={props.pointer} text={placement && !crosshair ? props.readout : null} />
      {placement &&
        crosshair &&
        createPortal(
          <svg
            aria-hidden="true"
            className="pointer-events-none absolute left-1/2 top-1/2 z-[2] -translate-x-1/2 -translate-y-1/2"
            width="34"
            height="34"
            viewBox="-17 -17 34 34"
            strokeLinecap="round"
          >
            <path d="M-14 0h9M5 0h9M0 -14v9M0 5v9M0 0h0" stroke="white" strokeWidth="5" />
            <path d="M-14 0h9M5 0h9M0 -14v9M0 5v9M0 0h0" stroke="#18181B" strokeWidth="2" />
          </svg>,
          container,
        )}
    </>
  )
}
