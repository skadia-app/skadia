import { useEffect, useRef } from 'react'
import { type Location, useLocation, useNavigate } from 'react-router-dom'
import type { PlannedRoute } from '@/api/routes'

// The route owner and the consumers must agree on which replacements
// only clear an initial handoff.
export function mapEntry({ state, search }: Location) {
  const params = new URLSearchParams(search)
  const id = params.get('edit_route_id')
  const editRouteId: string | undefined = state?.editRouteId || id?.trim()
  const draft: PlannedRoute | undefined = state?.plannerRouteDraft
  const validDraft = draft && draft.waypoints?.length >= 2 && draft.segments?.length ? draft : undefined
  const planner = Boolean(editRouteId || validDraft || params.get('planner') === '1')
  const segments = Boolean(state?.activateSegmentsOverlay)
  return { planner, segments, editRouteId, draft: validDraft, consume: Boolean(planner || id || segments) }
}

// Clear the shared entry only once the page can consume it. In particular,
// the account viewport and the lazy page may still be loading at route match.
export function useMapEntry() {
  const entry = mapEntry(useLocation())
  const navigate = useNavigate()
  const handled = useRef(false)
  useEffect(() => {
    if (handled.current) return
    handled.current = true
    if (entry.consume) navigate('/map', { replace: true, state: null })
  }, [])
  return entry
}
