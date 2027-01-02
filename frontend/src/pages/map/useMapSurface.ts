import { useEffect, useEffectEvent, useRef, useState, type RefObject } from 'react'
import type { StyleSpecification } from 'maplibre-gl'
import * as gl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { leavesGap, type FailedTile, type TileErrorEvent } from '@/lib/tileRetry'
import type { Camera } from './compare/comparison'

interface Options {
  container: RefObject<HTMLDivElement | null>
  style: StyleSpecification | string
  /** Where the map starts. */
  camera: () => Camera
  interactive: boolean
  /** Adds controls and listeners before the map is shown, and returns how to undo it. */
  attach: (map: gl.Map) => () => void
}

/**
 * A flat map that takes the place of the map page for a while, with what is
 * known about its state. Key the component by the style, so that old events
 * and tiles never carry over.
 */
export function useMapSurface({ container, style, camera, interactive, attach }: Options) {
  const mapRef = useRef<gl.Map | null>(null)
  const [version, setVersion] = useState(0)
  const [failed, setFailed] = useState(false)
  const [incomplete, setIncomplete] = useState(false)
  const [loading, setLoading] = useState(true)

  const open = useEffectEvent((element: HTMLDivElement) => {
    let map: gl.Map
    try {
      map = new gl.Map({
        container: element,
        ...camera(),
        interactive,
        trackResize: false,
        attributionControl: false,
        transformRequest: mapRequestTransform,
      })
    } catch {
      setFailed(true)
      return
    }
    mapRef.current = map
    const detachStatus = watchSurface(map, {
      ready: () => {
        setFailed(false)
        setVersion(v => v + 1)
      },
      fail: () => setFailed(true),
      setLoading,
      setIncomplete,
    })
    // Keep the transform out of the constructor. Otherwise removing a pending
    // style also waits for its load event, which may never arrive.
    try {
      map.setStyle(style, {
        transformStyle: (_, next) => ({ ...next, projection: { type: 'mercator' }, terrain: undefined }),
      })
    } catch {
      setFailed(true)
    }
    const detach = attach(map)
    return () => {
      detachStatus()
      detach()
      mapRef.current = null
      map.remove()
    }
  })
  useEffect(() => (container.current ? open(container.current) : undefined), [container])

  return { mapRef, version, failed, incomplete, loading }
}

interface Feedback {
  ready: () => void
  fail: () => void
  setLoading: (loading: boolean) => void
  setIncomplete: (incomplete: boolean) => void
}

function watchSurface(map: gl.Map, feedback: Feedback) {
  let ready = false
  let styleError = false
  const failedSources = new Map<string, gl.Source>()
  const gaps = new Set<FailedTile>()
  function refresh() {
    for (const tile of gaps) if (!leavesGap(tile)) gaps.delete(tile)
    for (const [id, source] of failedSources) {
      if (map.getSource(id) !== source) failedSources.delete(id)
    }
    feedback.setIncomplete(styleError || failedSources.size > 0 || gaps.size > 0)
  }
  const listeners = [
    map.on('error', event => {
      if (!ready) return feedback.fail()
      const { tile, sourceId } = event as TileErrorEvent
      if (tile) gaps.add(tile)
      else if (sourceId) {
        const source = map.getSource(sourceId)
        if (source) failedSources.set(sourceId, source)
      } else styleError = true
      refresh()
    }),
    map.on('sourcedata', event => {
      if (event.sourceDataType === 'metadata' && failedSources.delete(event.sourceId)) refresh()
    }),
    map.on('webglcontextlost', feedback.fail),
    map.on('style.load', () => {
      ready = true
      styleError = false
      feedback.ready()
    }),
    map.on('dataloading', () => feedback.setLoading(true)),
    map.on('idle', () => {
      refresh()
      feedback.setLoading(false)
    }),
  ]
  return () => {
    for (const listener of listeners) listener.unsubscribe()
  }
}
