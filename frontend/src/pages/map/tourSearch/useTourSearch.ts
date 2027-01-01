import { useCallback, useContext, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { holdCamera } from '@/lib/mapCamera'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { OpenTourActivity } from './MapActivityRoutes'
import type { ResultsReturn } from './results/TourSearchResults'
import type { PassageState } from './passages/PassageSearch'
import { captureViewport, type DrawingMode, type Selection } from './selection'

function supportsTourSearch(map: MapLibreMap) {
  return (map.getProjection()?.type ?? 'mercator') === 'mercator' && !map.getTerrain()
}

/** What the search opens with: the current view, the drawing of an area or the points A and B. */
export type SearchStart = 'viewport' | DrawingMode | 'passages'

export interface TourReturn extends ResultsReturn {
  passages: PassageState
}

// The map route keeps the editor, filters and camera. Only the geographic
// selection and a bookmark survive here, never a response or a line source.
export function useTourSearch(map: MapLibreMap | null, ready: boolean, beforeLeave: (map: MapLibreMap) => void) {
  const visit = useContext(OpenTourActivity)
  const [selection, setSelection] = useState<Selection | null>(null)
  const [start, setStart] = useState<SearchStart>('viewport')
  const [restore, setRestore] = useState<TourReturn>()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [flatMap, setFlatMap] = useState(false)
  const available = !!visit && ready && !!map && flatMap
  const unavailableReason = map && !flatMap ? t('map.tourSearch.unsupportedMap') : undefined
  const button = useRef<HTMLButtonElement>(null)
  const active = !!selection
  const wasActive = useRef(false)

  const close = useCallback(() => {
    setRestore(undefined)
    setSelection(null)
  }, [])
  // A drawing starts once, not again when the area editor or the whole search comes back.
  const drawingStarted = useCallback(() => setStart('viewport'), [])

  useLayoutEffect(() => {
    if (!map) return
    const check = () => setFlatMap(supportsTourSearch(map))
    check()
    map.on('style.load', check)
    map.on('styledata', check)
    map.on('terrain', check)
    map.on('projectiontransition', check)
    return () => {
      map.off('style.load', check)
      map.off('styledata', check)
      map.off('terrain', check)
      map.off('projectiontransition', check)
    }
  }, [map])

  useLayoutEffect(() => {
    if (map && !flatMap && active) {
      close()
      addToast({ type: 'warning', title: t('map.tourSearch.unsupportedMap') })
    }
  }, [map, flatMap, active, close, addToast, t])

  useLayoutEffect(() => {
    if (wasActive.current && !active) {
      const target = button.current
      ;(target && !target.disabled ? target : map?.getCanvas())?.focus({ preventScroll: true })
    }
    wasActive.current = active
    if (active && map) return holdCamera(map)
  }, [active, map])

  useLayoutEffect(() => {
    if (!active) return
    const hide = () => flushSync(close)
    window.addEventListener('pagehide', hide)
    return () => window.removeEventListener('pagehide', hide)
  }, [active, close])

  function open(tool: SearchStart = 'viewport') {
    if (!available || active || !supportsTourSearch(map)) return false
    const initial = captureViewport(map)
    if (!initial) {
      addToast({ type: 'warning', title: t('map.tourSearch.invalidView') })
      return false
    }
    setSelection(initial)
    setStart(tool)
    return true
  }

  function onOpenActivity(id: string, position: TourReturn) {
    if (!map || !visit || !id || !active) return
    // Unmount the reader before the route is hidden. Otherwise Activity
    // would retain its previous pages and highlights for the return render.
    flushSync(() => {
      setRestore(position)
      beforeLeave(map)
    })
    visit(id)
  }

  const overlay =
    available && selection
      ? { map, selection, close, commit: setSelection, start, drawingStarted, restore, onOpenActivity }
      : null
  return { active, available, unavailableReason, button, open, overlay }
}
