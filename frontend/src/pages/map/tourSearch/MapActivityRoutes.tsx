import { Activity, createContext, useEffect, useState, type ReactNode } from 'react'
import { flushSync } from 'react-dom'
import {
  type Location,
  type NavigationType,
  useLocation,
  useMatch,
  useNavigate,
  useNavigationType,
  useOutlet,
} from 'react-router-dom'
import { mapEntry } from '../mapEntry'

// Only a search hit can start the round trip. The protected user layout
// enclosing these routes is keyed by both account and login session.
export const OpenTourActivity = createContext<((id: string) => void) | null>(null)

interface Trip {
  from: string
  destination: string
  map: ReactNode
  detailKey: string | null
}

interface RouteState {
  key: string
  owner: string
  trip: Trip | null
  handoff: boolean
}

// A new entry always gets a fresh map, except when the map itself
// replaces its address to consume a planner or overlay handoff.
function enterMap(previous: RouteState, location: Location, action: NavigationType) {
  const returning = action === 'POP' && previous.trip?.from === location.key
  const cleared = action === 'REPLACE' && previous.handoff && !location.state && !location.search
  const owner = returning || cleared ? previous.owner : location.key
  return { key: location.key, owner, trip: null, handoff: mapEntry(location).consume }
}

// A chart tab or recording switch replaces the detail entry. A push
// from that page starts an independent visit.
function enterDetail(previous: RouteState, location: Location, action: NavigationType): RouteState {
  const { trip, key, owner } = previous
  const keep =
    trip &&
    (trip.detailKey === null
      ? action === 'PUSH' && location.pathname === trip.destination && key === trip.from
      : action === 'REPLACE' && key === trip.detailKey)
  return { key: location.key, owner, handoff: false, trip: keep ? { ...trip, detailKey: location.key } : null }
}

export function MapActivityRoutes() {
  const location = useLocation()
  const action = useNavigationType()
  const navigate = useNavigate()
  const onMap = !!useMatch('/map')
  const outlet = useOutlet()
  const [route, setRoute] = useState<RouteState>(() => ({
    key: location.key,
    owner: location.key,
    trip: null,
    handoff: onMap && mapEntry(location).consume,
  }))
  const { owner, trip } = route

  useEffect(() => {
    if (!trip) return
    const discard = () => flushSync(() => setRoute(current => ({ ...current, trip: null })))
    window.addEventListener('pagehide', discard)
    return () => window.removeEventListener('pagehide', discard)
  }, [trip])

  // Decide before rendering children so a new visit never shows the old map.
  if (route.key !== location.key) {
    setRoute(onMap ? enterMap(route, location, action) : enterDetail(route, location, action))
  }

  function open(id: string) {
    const destination = '/activities/' + encodeURIComponent(id)
    setRoute({ ...route, trip: { from: location.key, destination, map: outlet, detailKey: null } })
    navigate(destination)
  }

  return (
    <>
      {(onMap || trip) && (
        <Activity key={owner} mode={onMap ? 'visible' : 'hidden'}>
          <OpenTourActivity value={onMap ? open : null}>{onMap ? outlet : trip?.map}</OpenTourActivity>
        </Activity>
      )}
      {!onMap && outlet}
    </>
  )
}
