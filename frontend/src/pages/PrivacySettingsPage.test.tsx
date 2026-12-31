import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import PrivacySettingsPage from './PrivacySettingsPage'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'
import { cacheSegmentResults, expectSegmentResultsOutdated } from '@/test/segmentResults'

const mocks = vi.hoisted(() => ({
  listPrivacyZones: vi.fn(),
  deletePrivacyZone: vi.fn(),
  openModal: vi.fn(),
  updatePrivacyZone: vi.fn(),
  addToast: vi.fn(),
  popupHtml: [] as string[],
}))

vi.mock('@/api/privacy', () => ({
  listPrivacyZones: mocks.listPrivacyZones,
  deletePrivacyZone: mocks.deletePrivacyZone,
  updatePrivacyZone: mocks.updatePrivacyZone,
}))

vi.mock('@/api/rules', () => ({
  createCommuteRuleFromZones: vi.fn(),
}))

vi.mock('@/components/PrivacyZoneEditor', () => ({
  default: ({ onSaved }: { onSaved: (zone: unknown) => void }) => (
    <button
      type="button"
      onClick={() =>
        onSaved({
          id: 'zone-2',
          hidden_segments: [],
          hidden_places: [{ kind: 'place', id: 'place-1', name: 'Example parking' }],
          hidden_regions: [{ kind: 'region', id: 'region-1', name: 'Example park' }],
        })
      }
    >
      Store zone
    </button>
  ),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

vi.mock('@/lib/modal', () => ({
  useModal: () => ({ openModal: mocks.openModal }),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    style: { version: 8, sources: {}, layers: [] },
    styleKey: 'osm',
    layerKey: 'osm',
    layer: null,
    isLoading: false,
    isFallbackActive: false,
    baseLayers: [],
    overlays: [],
    disabled: [],
  }),
}))

vi.mock('maplibre-gl', () => {
  class MockMap {
    addControl = vi.fn()
    remove = vi.fn()
    on = vi.fn((event: string, cb: () => void) => {
      if (event === 'load') cb()
      return this
    })
    once = vi.fn((event: string, cb: () => void) => {
      if (event === 'style.load') cb()
      return this
    })
    off = vi.fn()
    setStyle = vi.fn()
    isStyleLoaded = vi.fn(() => true)
    getLayer = vi.fn(() => false)
    getSource = vi.fn(() => undefined)
    addSource = vi.fn()
    addLayer = vi.fn()
    removeLayer = vi.fn()
    removeSource = vi.fn()
    fitBounds = vi.fn()
  }
  class Marker {
    setLngLat = vi.fn(() => this)
    setPopup = vi.fn(() => this)
    addTo = vi.fn(() => this)
    remove = vi.fn()
    getElement = vi.fn(() => document.createElement('div'))
  }
  class Popup {
    setHTML = vi.fn((html: string) => {
      mocks.popupHtml.push(html)
      return this
    })
  }
  const api = {
    Map: MockMap,
    Marker,
    Popup,
    NavigationControl: class {},
    LngLatBounds: class {
      extend = vi.fn(() => this)
      isEmpty = vi.fn(() => false)
    },
  }
  return { ...api, default: api }
})

function renderPrivacySettings() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <PrivacySettingsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

describe('PrivacySettingsPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.stubGlobal('fetch', vi.fn())
    mocks.listPrivacyZones.mockResolvedValue([
      {
        id: 'zone-1',
        name: 'Private Zone',
        lat: 47.12345,
        lng: 11.12345,
        radius_m: 250,
        color: '#f97316',
        is_active: true,
        zone_type: 'circle',
        polygon: null,
      },
    ])
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('does not reverse-geocode private-zone coordinates through a hard-coded external endpoint', async () => {
    renderPrivacySettings()

    expect(await screen.findByText('Private Zone')).toBeInTheDocument()
    expect(screen.getByText(/820 ft/)).toBeInTheDocument()
    expect(screen.queryByText(/250 m/)).not.toBeInTheDocument()
    await waitFor(() => expect(mocks.listPrivacyZones).toHaveBeenCalled())
    expect(fetch).not.toHaveBeenCalled()
  })

  it('shows a zone name with markup as text in the map popup', async () => {
    mocks.popupHtml.length = 0
    mocks.listPrivacyZones.mockResolvedValue([
      {
        id: 'zone-1',
        name: MARKUP_NAME,
        lat: 47.12345,
        lng: 11.12345,
        radius_m: 250,
        color: '#f97316',
        is_active: true,
        zone_type: 'circle',
        polygon: null,
      },
    ])
    renderPrivacySettings()

    await waitFor(() => expect(mocks.popupHtml.length).toBeGreaterThan(0))
    expectMarkupNameAsText(mocks.popupHtml.at(-1) ?? '')
  })

  it('names the segments that became private when a zone is switched on', async () => {
    mocks.updatePrivacyZone.mockResolvedValue({
      id: 'zone-1',
      hidden_segments: [
        { id: 'segment-1', name: 'Example climb' },
        { id: 'segment-2', name: 'Example trail' },
      ],
      hidden_places: [],
      hidden_regions: [],
    })
    renderPrivacySettings()
    fireEvent.click(await screen.findByRole('button', { name: 'Deaktivieren' }))

    const dialog = await screen.findByRole('dialog', { name: 'Jetzt privat' })
    expect(within(dialog).getByRole('link', { name: 'Example climb' })).toHaveAttribute('href', '/segments/segment-1')
    expect(within(dialog).getByRole('link', { name: 'Example trail' })).toHaveAttribute('href', '/segments/segment-2')
    expect(dialog.querySelector('a[href="/segments?zone_hidden=true"]')).toBeInTheDocument()

    // A second change that was already on its way adds its segments.
    mocks.updatePrivacyZone.mockResolvedValue({
      id: 'zone-1',
      hidden_segments: [
        { id: 'segment-2', name: 'Example trail' },
        { id: 'segment-3', name: 'Example descent' },
      ],
      hidden_places: [{ kind: 'place', id: 'place-1', name: 'Example parking' }],
      hidden_regions: [],
    })
    fireEvent.click(screen.getByRole('button', { name: 'Deaktivieren', hidden: true }))
    expect(await within(dialog).findByRole('link', { name: 'Example descent' })).toBeInTheDocument()
    expect(within(dialog).getByRole('heading', { name: '3 Segmente' })).toBeInTheDocument()
    expect(within(dialog).getByRole('heading', { name: '1 Ort' })).toBeInTheDocument()
    expect(within(dialog).getAllByRole('listitem')).toHaveLength(4)

    fireEvent.click(within(dialog).getByRole('button'))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('names the places and areas that became private when a zone is stored in the editor', async () => {
    renderPrivacySettings()
    fireEvent.click(await screen.findByRole('button', { name: 'Neue Zone' }))
    fireEvent.click(screen.getByRole('button', { name: 'Store zone' }))
    const dialog = await screen.findByRole('dialog', { name: 'Jetzt privat' })
    expect(within(dialog).getByRole('link', { name: 'Example parking' })).toHaveAttribute(
      'href',
      '/objects/place/place-1',
    )
    expect(within(dialog).getByRole('link', { name: 'Example park' })).toHaveAttribute(
      'href',
      '/objects/region/region-1',
    )
    expect(dialog.querySelectorAll('a[href="/objects?own_private=true"]')).toHaveLength(2)
    expect(within(dialog).queryByRole('heading', { name: /Segment/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Store zone' })).not.toBeInTheDocument()
  })

  it('marks everything that shows segment times as outdated after a zone was changed or deleted', async () => {
    mocks.updatePrivacyZone.mockResolvedValue({
      id: 'zone-1',
      hidden_segments: [],
      hidden_places: [],
      hidden_regions: [],
    })
    mocks.deletePrivacyZone.mockResolvedValue(undefined)
    const client = renderPrivacySettings()

    cacheSegmentResults(client)
    fireEvent.click(await screen.findByRole('button', { name: 'Deaktivieren' }))
    await waitFor(() => expectSegmentResultsOutdated(client))

    cacheSegmentResults(client)
    fireEvent.click(screen.getByRole('button', { name: 'Löschen' }))
    mocks.openModal.mock.calls.at(-1)?.[0].buttons[1].onClick()
    await waitFor(() => expectSegmentResultsOutdated(client))
    expect(mocks.deletePrivacyZone).toHaveBeenCalledOnce()
  })

  it('stays quiet when nothing is affected and says when switching fails', async () => {
    mocks.updatePrivacyZone.mockResolvedValueOnce({
      id: 'zone-1',
      hidden_segments: [],
      hidden_places: [],
      hidden_regions: [],
    })
    renderPrivacySettings()
    fireEvent.click(await screen.findByRole('button', { name: 'Deaktivieren' }))
    await waitFor(() => expect(mocks.listPrivacyZones).toHaveBeenCalledTimes(2))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    mocks.updatePrivacyZone.mockRejectedValueOnce(new Error('offline'))
    fireEvent.click(screen.getByRole('button', { name: 'Deaktivieren' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', message: 'offline' })),
    )
  })
})
