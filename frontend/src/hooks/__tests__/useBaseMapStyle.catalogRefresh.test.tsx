import { useState, type ReactNode } from 'react'
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react'
import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  fetchAdminMapLayers,
  fetchMapLayers,
  fetchUserMapLayers,
  patchUserMapLayer,
  type MapLayer,
  type UserMapLayer,
} from '@/api/mapLayers'
import { useAdminMapLayers, useMapLayers } from '@/hooks/useMapLayers'
import { useUserMapLayersMutations } from '@/hooks/useUserMapLayers'
import { saveDefaultBaseStyle } from '@/lib/mapDefaults'

interface MapInstance {
  options: { style: unknown }
  setStyle: ReturnType<typeof vi.fn>
  remove: ReturnType<typeof vi.fn>
}
const state = vi.hoisted(() => ({ maps: [] as unknown[] }))
const maps = state.maps as MapInstance[]

vi.mock('@/api/mapLayers', () => ({
  fetchMapLayers: vi.fn(),
  fetchAdminMapLayers: vi.fn(),
  fetchUserMapLayers: vi.fn(),
  createUserMapLayer: vi.fn(),
  patchUserMapLayer: vi.fn(),
  deleteUserMapLayer: vi.fn(),
  bulkSortUserMapLayers: vi.fn(),
}))
vi.mock('@/providers/UserProvider', () => ({ ANONYMOUS_USER_ID: 'anon', useCurrentUserId: () => 'sample-user' }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: {}, isLoading: false }) }))
vi.mock('@/lib/theme', () => ({ useTheme: () => ({ theme: 'light' }) }))
vi.mock('@/lib/maplibre', () => ({
  LngLatBounds: class {
    extend() {
      return this
    }
  },
  Map: class {
    setStyle = vi.fn()
    remove = vi.fn()
    on = vi.fn()
    options: { style: unknown }
    constructor(options: { style: unknown }) {
      this.options = options
      state.maps.push(this)
    }
  },
}))

import { MapPreview } from '@/components/segment-editor/MapPreview'

const own: UserMapLayer = {
  id: 1,
  name: 'Sample map',
  role: 'base',
  source_kind: 'raster_tiles',
  url_template: 'https://tiles.example.test/v1/{z}/{x}/{y}.png',
  proxy_through_backend: false,
  default_opacity: 100,
  enabled: true,
  sort_order: 0,
  created_at: '',
  updated_at: '',
}
const instance: MapLayer = { ...own, scope: 'instance', key: 'instance', is_system: true }
const track = JSON.stringify({
  type: 'LineString',
  coordinates: [
    [1, 2],
    [2, 3],
  ],
})
const clients: QueryClient[] = []
const client = () => {
  const value = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  clients.push(value)
  return value
}
const wrap = (value: QueryClient) => {
  return ({ children }: { children: ReactNode }) => <QueryClientProvider client={value}>{children}</QueryClientProvider>
}

function EditingMap() {
  const [draft, setDraft] = useState('')
  return (
    <>
      <input aria-label="Draft" value={draft} onChange={event => setDraft(event.target.value)} />
      <MapPreview geojsonTrack={track} />
    </>
  )
}

describe('map catalog refresh after returning to a tab', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.clearAllMocks()
    maps.length = 0
    focusManager.setFocused(false)
    vi.mocked(fetchMapLayers).mockResolvedValue({ layers: [instance], system_visibility: {} })
    vi.mocked(fetchAdminMapLayers).mockResolvedValue({ layers: [instance], system_visibility: {} })
    vi.mocked(fetchUserMapLayers).mockResolvedValue([own])
  })

  afterEach(() => {
    cleanup()
    clients.splice(0).forEach(value => value.clear())
    focusManager.setFocused(undefined)
  })

  it('reloads a fresh own catalog after another tab saves, without remounting the map or losing a draft', async () => {
    let stored = own
    vi.mocked(fetchUserMapLayers).mockImplementation(async () => [stored])
    vi.mocked(patchUserMapLayer).mockImplementation(async (_id, body) => {
      if (typeof body.url_template === 'string') stored = { ...stored, url_template: body.url_template }
    })
    saveDefaultBaseStyle('user-base-1')
    const mapClient = client()
    render(<EditingMap />, { wrapper: wrap(mapClient) })
    await waitFor(() => expect(maps).toHaveLength(1))
    expect(JSON.stringify(maps[0].options.style)).toContain('/v1/')
    fireEvent.change(screen.getByRole('textbox', { name: 'Draft' }), { target: { value: 'Unfinished edit' } })

    const otherTab = renderHook(useUserMapLayersMutations, { wrapper: wrap(client()) })
    await act(async () => {
      await otherTab.result.current.update.mutateAsync({
        id: own.id,
        body: { url_template: 'https://tiles.example.test/v2/{z}/{x}/{y}.png' },
      })
    })
    const cached = mapClient.getQueryData<UserMapLayer[]>(['user-map-layers', 'sample-user'])
    expect(cached?.[0].url_template).toContain('/v1/')
    expect(maps[0].setStyle).not.toHaveBeenCalled()
    // The edit invalidated only the other tab's QueryClient. This catalog is still fresh.
    expect(mapClient.getQueryState(['user-map-layers', 'sample-user'])?.isInvalidated).toBe(false)
    act(() => focusManager.setFocused(true))

    await waitFor(() => expect(maps[0].setStyle).toHaveBeenCalledTimes(1))
    expect(JSON.stringify(maps[0].setStyle.mock.calls[0][0])).toContain('/v2/')
    expect(maps).toHaveLength(1)
    expect(maps[0].remove).not.toHaveBeenCalled()
    expect(screen.getByRole<HTMLInputElement>('textbox', { name: 'Draft' }).value).toBe('Unfinished edit')
  })

  it.each([
    ['instance', useMapLayers, fetchMapLayers, 'map-layers'],
    ['admin', useAdminMapLayers, fetchAdminMapLayers, 'admin-map-layers'],
  ] as const)('refreshes the fresh %s catalog on return', async (_name, useCatalog, fetchCatalog, key) => {
    const queryClient = client()
    const { result } = renderHook(useCatalog, { wrapper: wrap(queryClient) })
    await waitFor(() => expect(result.current.isLoaded).toBe(true))
    expect(result.current.base[0].url_template).toContain('/v1/')
    expect(queryClient.getQueryState([key])?.isInvalidated).toBe(false)
    vi.mocked(fetchCatalog).mockResolvedValue({
      layers: [{ ...instance, url_template: 'https://tiles.example.test/v2/{z}/{x}/{y}.png' }],
      system_visibility: {},
    })
    act(() => focusManager.setFocused(true))
    await waitFor(() => expect(result.current.base[0].url_template).toContain('/v2/'))
  })
})
