import { apiClient } from '@/api/client'
import { authSession } from '@/lib/authSession'
import { VIEW_MODES, type ViewMode } from '@/lib/mapFilterState'
import { type MapArea, MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'
import type { BaseStyle } from '@/lib/mapStyles'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'

const LEGACY_VIEWPORT_KEY = 'skadia-map-viewport'
const ENDPOINT = '/settings/map-viewport'
const SAVE_DELAY_MS = 500
const LOAD_TIMEOUT_MS = 5000

export interface StoredViewport {
  center: [number, number]
  zoom: number
  viewMode: ViewMode
  baseStyle: BaseStyle
}

export const INITIAL_MAP_CENTER: [number, number] = [10.45, 51.16]
export const INITIAL_MAP_ZOOM = 6

interface ViewportSession {
  userId: string
  ready: Promise<void>
  auth: typeof authSession
  controller: AbortController
  viewport: StoredViewport | null
  revision: number
  writing: boolean
  timer: ReturnType<typeof setTimeout> | null
  close: () => void
}

let active: ViewportSession | null = null

function current(state: ViewportSession | null): state is ViewportSession {
  return state !== null && active === state && state.auth === authSession && !state.controller.signal.aborted
}

function copy(viewport: StoredViewport): StoredViewport {
  return { ...viewport, center: [...viewport.center] }
}

function valid(value: unknown): value is StoredViewport {
  if (!value || typeof value !== 'object') return false
  const v = value as Partial<StoredViewport>
  return (
    Array.isArray(v.center) &&
    v.center.length === 2 &&
    [...v.center, v.zoom].every(value => typeof value === 'number' && Number.isFinite(value)) &&
    Math.abs(v.center[1]) <= 90 &&
    typeof v.zoom === 'number' &&
    v.zoom >= 0 &&
    v.zoom <= 24 &&
    VIEW_MODES.includes(v.viewMode as ViewMode) &&
    typeof v.baseStyle === 'string' &&
    v.baseStyle.trim().length > 0 &&
    new TextEncoder().encode(v.baseStyle).length <= 256 &&
    !Array.from(v.baseStyle).some(char => /\p{Cc}/u.test(char))
  )
}

/** Account-bound, transient snapshot. Never reads coordinates from browser storage. */
export function loadViewport(): StoredViewport | null {
  return current(active) && active.viewport ? copy(active.viewport) : null
}

/** What the main map showed last, at first what a new map shows. */
export function lastCamera(): Pick<StoredViewport, 'center' | 'zoom'> {
  return loadViewport() ?? { center: INITIAL_MAP_CENTER, zoom: INITIAL_MAP_ZOOM }
}

/** The section the main map showed last, as large as the window. It ends at the date line. */
export function shownArea(): MapArea {
  const { center, zoom } = lastCamera()
  // The zoom of the map counts in tiles of 512 pixels, that of world pixels in smaller ones.
  const z = zoom + 1
  const x = lngToWorldX(((((center[0] + 180) % 360) + 360) % 360) - 180, z)
  const y = latToWorldY(Math.min(MAX_LATITUDE, Math.max(-MAX_LATITUDE, center[1])), z)
  const [right, down] = [window.innerWidth / 2, window.innerHeight / 2]
  return [
    Math.max(-MAX_LONGITUDE, worldXToLng(x - right, z)),
    Math.max(-MAX_LATITUDE, worldYToLat(y + down, z)),
    Math.min(MAX_LONGITUDE, worldXToLng(x + right, z)),
    Math.min(MAX_LATITUDE, worldYToLat(y - down, z)),
  ]
}

function scheduleSave(state: ViewportSession) {
  if (state.timer) clearTimeout(state.timer)
  state.timer = setTimeout(() => {
    state.timer = null
    void persist(state)
  }, SAVE_DELAY_MS)
}

async function persist(state: ViewportSession) {
  if (!current(state) || state.writing || !state.viewport) return
  state.writing = true
  const revision = state.revision
  try {
    await apiClient<StoredViewport>(ENDPOINT, {
      method: 'PUT',
      body: copy(state.viewport),
      signal: state.controller.signal,
      cache: 'no-store',
    })
    // A response must not replace a more recent camera or preference choice.
  } catch {
    // Keep this session's camera usable offline. The next interaction retries.
  } finally {
    state.writing = false
    if (current(state) && state.revision !== revision) scheduleSave(state)
  }
}

/** Capture the current session so a disposed map cannot write into the next account. */
export function createViewportWriter(): (viewport: StoredViewport) => void {
  const state = active
  return viewport => {
    if (!current(state) || !valid(viewport)) return
    state.viewport = copy(viewport)
    state.revision++
    scheduleSave(state)
  }
}

/** Lazily hydrate for a camera consumer after the authenticated profile is known. */
export function beginViewportSession(userId: string) {
  if (current(active) && active.userId === userId) return { ready: active.ready, close: active.close }
  active?.close()
  try {
    // An unscoped legacy position has no trustworthy owner. Do not migrate it.
    localStorage.removeItem(LEGACY_VIEWPORT_KEY)
  } catch {
    // Browser storage can be disabled; it is not needed for this preference.
  }
  const state: ViewportSession = {
    userId,
    ready: Promise.resolve(),
    auth: authSession,
    controller: new AbortController(),
    viewport: null,
    revision: 0,
    writing: false,
    timer: null,
    close: () => {
      state.controller.abort()
      if (state.timer) clearTimeout(state.timer)
      state.auth.streams.signal.removeEventListener('abort', state.close)
      state.viewport = null
      if (active === state) active = null
    },
  }
  active = state
  state.auth.streams.signal.addEventListener('abort', state.close, { once: true })
  if (state.auth.streams.signal.aborted) state.close()

  const ready = (async () => {
    if (!current(state)) return
    const read = new AbortController()
    let timeout: ReturnType<typeof setTimeout> | undefined
    const deadline = new Promise<null>(resolve => {
      timeout = setTimeout(() => {
        read.abort()
        resolve(null)
      }, LOAD_TIMEOUT_MS)
    })
    try {
      const viewport = await Promise.race([
        apiClient<unknown>(ENDPOINT, {
          signal: AbortSignal.any([state.controller.signal, read.signal]),
          cache: 'no-store',
        }),
        deadline,
      ])
      if (current(state) && !read.signal.aborted && state.revision === 0) {
        state.viewport = valid(viewport) ? copy(viewport) : null
      }
    } catch {
      // A failed preference load must not prevent use of the rest of the app.
    } finally {
      clearTimeout(timeout)
    }
  })()
  state.ready = ready
  return { ready, close: state.close }
}
