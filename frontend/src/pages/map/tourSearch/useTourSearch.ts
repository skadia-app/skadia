import { useContext, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { holdCamera } from '@/lib/mapCamera'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { OpenTourActivity } from './MapActivityRoutes'
import type { ResultsReturn } from './results/TourSearchResults'
import { captureViewport, type Selection } from './selection'

// The map route keeps the editor, filters and camera. Only the geographic
// selection and a bookmark survive here, never a response or a line source.
export function useTourSearch(map: MapLibreMap | null, ready: boolean, beforeLeave: (map: MapLibreMap) => void) {
  const visit = useContext(OpenTourActivity)
  const [selection, setSelection] = useState<Selection | null>(null)
  const [restore, setRestore] = useState<ResultsReturn>()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const available = !!visit && ready && !!map
  const button = useRef<HTMLButtonElement>(null)
  const active = !!selection
  const wasActive = useRef(false)

  function close() {
    setRestore(undefined)
    setSelection(null)
  }

  useLayoutEffect(() => {
    if (wasActive.current && !active) (button.current ?? map?.getCanvas())?.focus({ preventScroll: true })
    wasActive.current = active
    if (active && map) return holdCamera(map)
  }, [active, map])

  useLayoutEffect(() => {
    if (!active) return
    const hide = () => flushSync(close)
    window.addEventListener('pagehide', hide)
    return () => window.removeEventListener('pagehide', hide)
  }, [active])

  function open() {
    if (!available || active) return false
    const initial = captureViewport(map)
    if (!initial) {
      addToast({ type: 'warning', title: t('map.tourSearch.invalidView') })
      return false
    }
    setSelection(initial)
    return true
  }

  function onOpenActivity(id: string, position: ResultsReturn) {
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
    available && selection ? { map, selection, close, commit: setSelection, restore, onOpenActivity } : null
  return { active, available, button, open, overlay }
}
