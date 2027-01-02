import { useReducer, useRef } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { vi } from 'vitest'
import { clearETagCache } from '@/api/client'
import type { PlannedRoute } from '@/api/routes'
import type { RoutingProfileEntry } from '@/api/routingProfiles'
import { ToastContainer } from '@/components/Toast'
import { clearMigrationCache } from '@/hooks/migrateRoute'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import { UserProvider } from '@/providers/UserProvider'
import { makeRouteClosures } from '@/test-utils/closureFixtures'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import { PlannerDialogs, PlannerSidebar } from './PlannerPanels'
import { useMapPlanner } from './useMapPlanner'

type LatLng = [number, number]

/** Three places in a row, joined by ways. */
export function makePlannedRoute(overrides: Partial<PlannedRoute> = {}): PlannedRoute {
  const places: LatLng[] = [
    [47, 11],
    [47.1, 11.1],
    [47.2, 11.2],
  ]
  return makeFakeRoute({
    id: 'draft',
    sport_type: 'cycling',
    sub_type: 'gravel_cycling',
    profile: 'gravel',
    waypoints: places.map((latlng, i) => ({
      id: `wp${i}`,
      latlng,
      type: i === 0 ? 'start' : i === places.length - 1 ? 'end' : 'via',
    })),
    segments: places.slice(1).map((to, i) => ({
      from_waypoint: `wp${i}`,
      to_waypoint: `wp${i + 1}`,
      mode: 'routed',
      geometry: { type: 'LineString', coordinates: [places[i], to].map(([lat, lng]) => [lng, lat]) },
      control_points: [],
      smooth: false,
      distance_m: 1000,
      elevation_gain: 20,
      elevation_loss: 10,
      elevation_profile: [
        { dist_m: 0, ele_m: 500 },
        { dist_m: 1000, ele_m: 510 },
      ],
    })),
    route_schema_version: 1,
    ...overrides,
  })
}

interface ServerRequest {
  method: string
  path: string
  body: Record<string, unknown>
  ifMatch: string | null
}
type Answer = { status?: number; body: unknown; etag?: string }

const json = ({ status = 200, body, etag }: Answer) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', ...(etag && { ETag: etag }) },
  })

const available = { configured: true, available: true }
const profile: PlannedRoute['elevation_profile'] = [
  { dist_m: 0, ele_m: 500 },
  { dist_m: 3000, ele_m: 520 },
]

/** Every server brings its base profiles. This one is used by the planned route. */
const gravel: RoutingProfileEntry = {
  id: 'gravel',
  name: 'gravel',
  engine: 'badrouter',
  base_profile: 'gravel',
  sport_types: ['cycling'],
  predicates: [{ sport: 'cycling', sub_type: 'gravel' }],
  modifier_filters: {},
  source: 'system',
  config: null,
  editable: false,
}

/** What the server answers no matter what is stored. */
const settings: Record<string, unknown> = {
  '/me': { user_id: 'example', locale: 'de', units: 'metric' },
  '/capabilities': {
    routing: true,
    brouter: true,
    badrouter: true,
    route_suggestion: true,
    features: { routing: available, brouter: available, badrouter: available, route_suggestion: available },
  },
  '/routing/profiles': { profiles: [gravel] },
  '/geo-notices/route-closures': makeRouteClosures(),
  '/geo-notices/status': { server_time: '2030-01-10T12:00:00Z', tile_state: 'a', sources: [] },
  '/tags': [
    { id: '11111111-1111-4111-8111-111111111111', name: 'Alpen', color: '#2563eb', is_system: false },
    { id: '22222222-2222-4222-8222-222222222222', name: 'Favorit', color: '#16a34a', is_system: false },
  ],
}

function straightWay({ from, to }: ServerRequest['body']) {
  const coordinates = [from, to].map(place => [...(place as LatLng)].reverse())
  const properties = { distance_m: 3000, ascent_m: 20, descent_m: 0, elevation_profile: profile }
  const feature = { type: 'Feature', geometry: { type: 'LineString', coordinates }, properties }
  return { type: 'FeatureCollection', features: [feature] }
}

/** The API of a server that stores routes and connects two places with a straight way. */
function createServer() {
  const requests: ServerRequest[] = []
  const routes = new Map<string, PlannedRoute>()
  const overrides = new Map<string, () => Answer | Promise<Answer>>()
  const always = new Map<string, () => Answer | Promise<Answer>>()

  const create = (body: ServerRequest['body']): Answer => {
    const id = `route${routes.size + 1}`
    const created = { ...makePlannedRoute(), ...body, id, version: 1, tags: [] } as PlannedRoute
    routes.set(id, created)
    return { status: 201, body: created, etag: '"1"' }
  }

  const gpxOperations = new Map<string, string>()
  const createGpx = (body: ServerRequest['body']): Answer => {
    const operationId = String(body.operation_id ?? '')
    const existingId = operationId ? gpxOperations.get(operationId) : undefined
    if (existingId && routes.has(existingId)) {
      const stored = routes.get(existingId)!
      return { status: 200, body: stored }
    }
    const routeBody = (body.route ?? {}) as Partial<PlannedRoute>
    const tagIds = Array.isArray(body.tag_ids) ? (body.tag_ids as string[]) : []
    const allTags = settings['/tags'] as { id: string; name: string; color: string }[]
    const tags = allTags.filter(tag => tagIds.includes(tag.id))
    const id = `gpx-route-${routes.size + 1}`
    const created = { ...makePlannedRoute(), ...routeBody, id, version: 1, tags } as PlannedRoute
    routes.set(id, created)
    if (operationId) gpxOperations.set(operationId, id)
    return { status: 201, body: created }
  }

  const change = (stored: PlannedRoute, { body, ifMatch }: ServerRequest): Answer => {
    const etag = `"${stored.version}"`
    if (ifMatch !== null && ifMatch !== etag) return { status: 412, body: stored, etag }
    const changed = { ...stored, ...body, version: stored.version! + 1 }
    routes.set(stored.id, changed)
    return { body: changed, etag: `"${changed.version}"` }
  }

  const answer = (request: ServerRequest): Answer => {
    const { method, path, body } = request
    if (path in settings) return { body: settings[path] }
    if (path === '/routing/route-internal') return { body: straightWay(body) }
    if (path === '/routes/gpx' && method === 'POST') return createGpx(body)
    if (path === '/routes' && method === 'POST') return create(body)
    const stored = routes.get(path.split('/')[2])
    if (!stored || path.endsWith('/tags')) return { body: {} }
    return method === 'PATCH' ? change(stored, request) : { body: stored, etag: `"${stored.version}"` }
  }

  vi.stubGlobal('fetch', async (url: string, init: RequestInit = {}) => {
    const request: ServerRequest = {
      method: init.method ?? 'GET',
      path: String(url).replace('/api/v1', '').replace(/\?.*/, ''),
      body: typeof init.body === 'string' ? JSON.parse(init.body) : {},
      ifMatch: new Headers(init.headers).get('If-Match'),
    }
    requests.push(request)
    const key = `${request.method} ${request.path}`
    const once = overrides.get(key)
    overrides.delete(key)
    return json(await (once ?? always.get(key) ?? (() => answer(request)))())
  })

  return {
    routes,
    /** The requests of a method, optionally to paths that start like this. */
    sent: (method: string, path = '') => requests.filter(r => r.method === method && r.path.startsWith(path)),
    /** Answers the next such request differently. */
    answerOnce: (method: string, path: string, next: () => Answer | Promise<Answer>) =>
      overrides.set(`${method} ${path}`, next),
    /** Answers all such requests differently. */
    answerAlways: (method: string, path: string, next: () => Answer | Promise<Answer>) =>
      always.set(`${method} ${path}`, next),
    /** Holds the next such request back until the returned function is called. */
    holdOnce(method: string, path: string) {
      let release!: () => void
      const released = new Promise<void>(resolve => {
        release = resolve
      })
      overrides.set(`${method} ${path}`, async () => {
        await released
        return answer({ ...requests.filter(r => r.method === method && r.path === path).at(-1)! })
      })
      return () => act(async () => release())
    },
  }
}

export const fitRoute = vi.fn()
type MapPlanner = ReturnType<typeof useMapPlanner>

function Page({
  mapReady,
  paused,
  onRender,
}: {
  mapReady: boolean
  paused: boolean
  onRender: (page: MapPlanner, showMap: () => void) => void
}) {
  const [mapVersion, showMap] = useReducer((version: number) => version + 1, mapReady ? 1 : 0)
  const page = useMapPlanner(useRef(null), mapVersion, {} as UseBaseMapStyleResult, paused)
  page.routePlannerMapRef.current =
    mapVersion > 0 ? { setHoverPoint: vi.fn(), fitBoundsToBBox: vi.fn(), fitBoundsToFullRoute: fitRoute } : null
  onRender(page, showMap)
  return (
    <>
      <PlannerSidebar {...page.sidebar} viewMode="off" setViewMode={() => {}} />
      <PlannerDialogs {...page.dialogs} />
    </>
  )
}

interface Setup {
  /** Opened as an unsaved route. */
  draft?: PlannedRoute
  /** The routes of the server. The first one is opened. */
  saved?: PlannedRoute[]
  /** The opened route arrives when `arrive` is called. */
  slow?: boolean
  /** Otherwise the map comes with `showMap`. */
  mapReady?: boolean
}

/** The planner of the map page with its panel, dialogs and messages, but without a map. */
export async function renderPlanner({ draft, saved, slow, mapReady = true }: Setup = {}) {
  cleanup()
  localStorage.clear()
  clearETagCache()
  clearMigrationCache()
  fitRoute.mockClear()
  const server = createServer()
  for (const route of saved ?? []) server.routes.set(route.id, { version: 1, ...route })
  const arrive = slow ? server.holdOnce('GET', `/routes/${saved![0].id}`) : async () => {}
  let current: MapPlanner | undefined
  let showMap!: () => void

  const state = saved ? { editRouteId: saved[0].id } : { plannerRouteDraft: draft }
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const tree = (onMap: boolean, paused = false) => (
    <QueryClientProvider client={client}>
      <ToastProvider>
        <UserProvider>
          <ModalProvider>
            <MemoryRouter initialEntries={[{ pathname: '/map', state }]}>
              {onMap && (
                <Page
                  mapReady={mapReady}
                  paused={paused}
                  onRender={(page, show) => {
                    current = page
                    showMap = show
                  }}
                />
              )}
            </MemoryRouter>
          </ModalProvider>
        </UserProvider>
        <ToastContainer />
      </ToastProvider>
    </QueryClientProvider>
  )
  const view = render(tree(true))
  await waitFor(() => current !== undefined || Promise.reject(new Error('not rendered')))
  if (draft || (saved && !slow)) await screen.findAllByTitle('Wegpunkt entfernen')
  return {
    server,
    arrive,
    showMap: () => act(async () => showMap()),
    pause: (paused: boolean) => act(async () => view.rerender(tree(true, paused))),
    planner: () => current!.sidebar.planner,
    page: () => current!,
    /** Shows another page of the app. */
    leaveMap: () => act(async () => view.rerender(tree(false))),
  }
}

let client: QueryClient
/** Waits until no request to save is running. */
const untilSaved = () => waitFor(() => client.isMutating() === 0 || Promise.reject(new Error('busy')))

export const button = (name: string | RegExp) => screen.getByRole('button', { name })
/** The button of the panel that saves the route; its name tells whether the route exists. */
export const saveButton = () => within(document.body).getByRole('button', { name: /^(Speichern|Aktualisieren)$/ })
export const untilSavable = () => waitFor(() => saveButton().matches(':enabled') || Promise.reject(new Error('busy')))

export async function openSaveDialog() {
  await untilSavable()
  await act(async () => void fireEvent.click(saveButton()))
}

/** Fills in the dialog for a new route and saves it. */
export async function saveNewRoute(name: string) {
  await openSaveDialog()
  const dialog = within(screen.getByRole('dialog'))
  fireEvent.change(dialog.getByPlaceholderText(/Alpenüberquerung/), { target: { value: name } })
  await pressSaveInDialog()
}

export async function pressSaveInDialog() {
  const dialog = within(screen.getByRole('dialog'))
  await act(async () => void fireEvent.click(dialog.getByRole('button', { name: 'Speichern' })))
  await untilSaved()
}

export async function removeWaypoint(index: number) {
  await act(async () => void fireEvent.click(screen.getAllByTitle('Wegpunkt entfernen')[index]))
}
