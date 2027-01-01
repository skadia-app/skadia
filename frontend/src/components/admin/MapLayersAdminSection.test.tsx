// Tests for MapLayersAdminSection
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'
import { MapLayersAdminSection } from './MapLayersAdminSection'
import type { MapLayer } from '@/api/mapLayers'
import { ApiError } from '@/api/client'
import { i18n } from '@/i18n/i18n'
import { wms130 } from '@/test/wmsService'
import { tileGrid, tileLayer, tileTemplate, wmts } from '@/test/wmtsService'

// ── Mocks ─────────────────────────────────────────────────────────────────────

const mockFetchMapLayers = vi.fn()
const mockFetchAdminMapLayers = vi.fn()
const mockCreateMapLayer = vi.fn()
const mockPatchMapLayer = vi.fn()
const mockDeleteMapLayer = vi.fn()
const mockBulkSortMapLayers = vi.fn()
const mockGetCapabilities = vi.fn()

vi.mock('@/api/mapLayers', async () => {
  const actual = await vi.importActual<typeof import('@/api/mapLayers')>('@/api/mapLayers')
  return {
    ...actual,
    fetchMapLayers: (...args: unknown[]) => mockFetchMapLayers(...args),
    fetchAdminMapLayers: (...args: unknown[]) => mockFetchAdminMapLayers(...args),
    createMapLayer: (...args: unknown[]) => mockCreateMapLayer(...args),
    patchMapLayer: (...args: unknown[]) => mockPatchMapLayer(...args),
    deleteMapLayer: (...args: unknown[]) => mockDeleteMapLayer(...args),
    bulkSortMapLayers: (...args: unknown[]) => mockBulkSortMapLayers(...args),
  }
})

vi.mock('@/api/routes', () => ({
  getCapabilities: () => mockGetCapabilities(),
}))

// mapStyles: use real opacityPercentToFloat
vi.mock('@/lib/mapStyles', async () => {
  const actual = await vi.importActual<typeof import('@/lib/mapStyles')>('@/lib/mapStyles')
  return actual
})

// ── Fixtures ─────────────────────────────────────────────────────────────────

const NEW_ADDRESS = 'https://tiles.example.org/{z}/{x}/{y}.png'

const SYSTEM_LAYER: MapLayer = {
  id: 1,
  key: 'osm',
  role: 'base',
  name: 'OSM Standard',
  source_kind: 'raster_tiles',
  url_template: 'https://tile.openstreetmap.org/{z}/{x}/{y}.png',
  attribution: '© OSM',
  min_zoom: 0,
  max_zoom: 19,
  default_opacity: 1,
  scope: 'instance',
  is_system: true,
  enabled: true,
  sort_order: 1,
  proxy_through_backend: false,
  requires_capability: undefined,
  created_at: '2025-01-01T00:00:00Z',
  updated_at: '2025-01-01T00:00:00Z',
}

const USER_LAYER: MapLayer = {
  id: 2,
  key: 'custom1',
  role: 'overlay',
  name: 'Mein Overlay',
  source_kind: 'raster_tiles',
  url_template: 'https://overlay.example.com/{z}/{x}/{y}.png',
  default_opacity: 0.8,
  scope: 'instance',
  is_system: false,
  enabled: true,
  sort_order: 2,
  proxy_through_backend: false,
  requires_capability: 'offline_map',
  created_at: '2025-01-01T00:00:00Z',
  updated_at: '2025-01-15T12:00:00Z',
}

const MOCK_RESPONSE = {
  layers: [SYSTEM_LAYER, USER_LAYER],
  system_visibility: {},
}

// ── Wrapper ───────────────────────────────────────────────────────────────────

function makeWrapper() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  function Wrapper({ children }: { children: ReactNode }) {
    return (
      <ToastProvider>
        <QueryClientProvider client={qc}>
          {children}
          <ToastContainer />
        </QueryClientProvider>
      </ToastProvider>
    )
  }
  return Wrapper
}

// ── Tests ─────────────────────────────────────────────────────────────────────

describe('MapLayersAdminSection', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    vi.clearAllMocks()
    mockFetchMapLayers.mockResolvedValue(MOCK_RESPONSE)
    mockFetchAdminMapLayers.mockResolvedValue(MOCK_RESPONSE)
    mockCreateMapLayer.mockResolvedValue({ ...SYSTEM_LAYER, id: 99 })
    mockPatchMapLayer.mockResolvedValue(undefined)
    mockDeleteMapLayer.mockResolvedValue(undefined)
    mockBulkSortMapLayers.mockResolvedValue(undefined)
    mockGetCapabilities.mockResolvedValue({ offline_map: true, brouter: false })
  })

  it('renders layer list with system and user-defined layers', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => {
      expect(screen.getByText('OSM Standard')).toBeInTheDocument()
    })
    expect(screen.getByText('Mein Overlay')).toBeInTheDocument()
  })

  it('localizes visible admin layer controls in English', async () => {
    await i18n.changeLanguage('en')

    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })

    await waitFor(() => expect(screen.getByText('OSM Standard')).toBeInTheDocument())
    expect(screen.getByText('Map layers (admin)')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Add layer' })).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Edit' }).length).toBeGreaterThan(0)
    expect(screen.getAllByRole('button', { name: 'Delete' }).length).toBeGreaterThan(0)
    expect(screen.queryByText('Karten-Layer (Admin)')).not.toBeInTheDocument()
  })

  it('Delete button is disabled for is_system=true rows', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => {
      expect(screen.getByText('OSM Standard')).toBeInTheDocument()
    })

    // Find delete button in the system row — it has text "Löschen"
    const rows = screen.getAllByRole('listitem')
    const systemRow = rows.find(r => r.textContent?.includes('OSM Standard'))!
    const deleteBtn = Array.from(systemRow.querySelectorAll('button')).find(
      b => b.textContent?.trim() === 'Löschen',
    ) as HTMLButtonElement
    expect(deleteBtn).toBeDisabled()
  })

  it('Delete button is enabled for non-system rows', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => {
      expect(screen.getByText('Mein Overlay')).toBeInTheDocument()
    })
    const rows = screen.getAllByRole('listitem')
    const customRow = rows.find(r => r.textContent?.includes('Mein Overlay'))!
    const deleteBtn = Array.from(customRow.querySelectorAll('button')).find(
      b => b.textContent?.trim() === 'Löschen',
    ) as HTMLButtonElement
    expect(deleteBtn).not.toBeDisabled()
  })

  it('fills a new layer from a template', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(screen.getByLabelText('Aus Vorlage (optional)'), { target: { value: 'bavariaRockfall' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(mockCreateMapLayer).toHaveBeenCalledOnce())
    expect(mockCreateMapLayer.mock.calls[0][0]).toMatchObject({
      name: 'Steinschlag und Felssturz Bayern (Gefahrenhinweis)',
      role: 'overlay',
      source_kind: 'raster_tiles',
      min_zoom: 11,
      tile_size: 512,
      default_opacity: 60,
      enabled: true,
    })
  })

  it.each([
    {
      control: 'checkbox',
      service: wms130({ layers: '<Layer><Name>relief</Name><Title>Relief</Title><CRS>EPSG:3857</CRS></Layer>' }),
      name: 'Relief',
      address: /&LAYERS=relief&STYLES=&.*&TRANSPARENT=FALSE/,
      attribution: 'Karten von Beispielland',
    },
    {
      control: 'radio',
      service: wmts(
        tileLayer({
          name: 'relief',
          content: tileTemplate('https://tiles.example.org/{TileMatrix}/{TileCol}/{TileRow}'),
        }) + tileGrid(),
      ),
      name: 'Karte relief',
      address: /^https:\/\/tiles\.example\.org\/\{z\}\/\{x\}\/\{y\}$/,
      attribution: 'Amt &amp; Söhne',
    },
  ])(
    'stores a chosen layer of a map service without further changes (%#)',
    async ({ control, service, name, address, attribution }) => {
      vi.stubGlobal('fetch', () => Promise.resolve(new Response(service)))
      render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
      fireEvent.click(screen.getByText(/^Kartendienst durchsuchen/))
      fireEvent.change(screen.getByLabelText('Adresse des Dienstes'), {
        target: { value: 'https://maps.example.org/wms' },
      })
      fireEvent.click(screen.getByRole('button', { name: 'Ebenen anzeigen', hidden: true }))
      fireEvent.click(await screen.findByRole(control, { name: /^(?:Relief|Karte relief)/, hidden: true }))
      fireEvent.click(screen.getByRole('radio', { name: 'Karte (Basis)', hidden: true }))
      fireEvent.click(screen.getByRole('button', { name: 'Felder ausfüllen', hidden: true }))
      fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
      vi.unstubAllGlobals()

      await waitFor(() => expect(mockCreateMapLayer).toHaveBeenCalledOnce())
      expect(mockCreateMapLayer.mock.calls[0][0]).toMatchObject({
        name,
        role: 'base',
        source_kind: 'raster_tiles',
        url_template: expect.stringMatching(address),
        attribution,
        enabled: true,
      })
    },
  )

  it('Add-Modal-Submit calls createMapLayer with correct body', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('OSM Standard')).toBeInTheDocument())

    // Click the "Layer hinzufügen" header button (not the modal h2)
    const addBtn = screen.getAllByRole('button').find(b => b.textContent === 'Layer hinzufügen')!
    fireEvent.click(addBtn)
    await waitFor(() => expect(screen.getByText('Layer hinzufügen', { selector: 'h2' })).toBeInTheDocument())

    // Fill name — label with htmlFor="layer-modal-name"
    const nameInput = screen.getByLabelText(/Name/)
    fireEvent.change(nameInput, { target: { value: 'Neuer Layer' } })
    fireEvent.change(screen.getByLabelText('URL-Vorlage (Tile-URL)'), { target: { value: NEW_ADDRESS } })

    // Save button
    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)

    await waitFor(() => expect(mockCreateMapLayer).toHaveBeenCalledOnce())
    const body = mockCreateMapLayer.mock.calls[0][0] as Partial<MapLayer>
    expect(body.name).toBe('Neuer Layer')
    expect(body.role).toBe('base')
    expect(body.url_template).toBe(NEW_ADDRESS)
    expect(body.sort_order).toBe(3)
  })

  it('saves another order and takes the next move from the list it has led to', async () => {
    const [first, second] = [1, 2].map(id => ({
      ...SYSTEM_LAYER,
      id,
      key: `map-${id}`,
      name: `Map ${id}`,
      sort_order: id,
    }))
    mockFetchAdminMapLayers.mockResolvedValue({ ...MOCK_RESPONSE, layers: [first, second] })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    const button = await screen.findByRole('button', { name: 'Map 2 nach oben' })
    let answer = (_: unknown) => {}
    mockFetchAdminMapLayers.mockReturnValue(new Promise(resolve => (answer = resolve)))
    fireEvent.click(button)
    await waitFor(() => expect(mockFetchAdminMapLayers).toHaveBeenCalledTimes(2))
    expect(mockBulkSortMapLayers.mock.calls[0][0]).toEqual([
      { id: 2, sort_order: 1 },
      { id: 1, sort_order: 2 },
    ])
    fireEvent.click(button)
    fireEvent.click(screen.getByRole('button', { name: 'Map 1 nach unten' }))
    expect(mockBulkSortMapLayers).toHaveBeenCalledOnce()

    answer({
      ...MOCK_RESPONSE,
      layers: [
        { ...second, sort_order: 1 },
        { ...first, sort_order: 2 },
      ],
    })
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Map 1 nach oben' })).toHaveAttribute('aria-disabled', 'false'),
    )
  })

  it('moves base maps and overlays each among themselves', async () => {
    const layer = (id: number, sort_order: number, extra: Partial<MapLayer>) => ({
      ...SYSTEM_LAYER,
      id,
      key: `map-${id}`,
      name: `Map ${id}`,
      sort_order,
      ...extra,
    })
    mockFetchAdminMapLayers.mockResolvedValue({
      ...MOCK_RESPONSE,
      layers: [
        layer(1, 1, { category: 'topographic' }),
        layer(2, 2, { category: 'topographic' }),
        layer(3, 3, { category: 'topographic' }),
        layer(4, 8, {}),
        // Added before layers had a category or a position of their own.
        layer(5, 0, { role: 'overlay' }),
      ],
    })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    const maps = within(await screen.findByRole('region', { name: 'Basiskarten' }))
    expect(maps.getAllByRole('list').map(list => list.textContent?.match(/Map \d/g))).toEqual([
      ['Map 1', 'Map 2', 'Map 3'],
      ['Map 4'],
    ])
    expect(within(screen.getByRole('region', { name: 'Overlays' })).getByText('Map 5')).toBeInTheDocument()
    fireEvent.click(maps.getByRole('button', { name: 'Map 3 nach oben' }))
    await waitFor(() => expect(mockBulkSortMapLayers).toHaveBeenCalledOnce())
    expect(mockBulkSortMapLayers.mock.calls[0][0]).toEqual([
      { id: 3, sort_order: 2 },
      { id: 2, sort_order: 3 },
    ])
  })

  it('Capability field is a dropdown (not free text)', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('Mein Overlay')).toBeInTheDocument())

    // Click the Bearbeiten button on the Mein Overlay row (second Bearbeiten button)
    const editBtns = screen.getAllByRole('button', { name: /Bearbeiten/ })
    // Find the one that's in the Mein Overlay row
    const rows = screen.getAllByRole('listitem')
    const customRow = rows.find(r => r.textContent?.includes('Mein Overlay'))!
    const editBtn = Array.from(customRow.querySelectorAll('button')).find(b => b.textContent?.trim() === 'Bearbeiten')!
    fireEvent.click(editBtn)

    await waitFor(() => expect(screen.getByText('Layer bearbeiten')).toBeInTheDocument())

    // The capability field must be a <select> (id=layer-modal-cap, labeled "Benötigt Fähigkeit")
    const capSelect = screen.getByLabelText(/Fähigkeit/)
    expect(capSelect.tagName).toBe('SELECT')

    // Suppress unused var warning
    void editBtns
  })

  it('treats feature-state availability as satisfying requires_capability', async () => {
    mockGetCapabilities.mockResolvedValue({
      features: {
        offline_map: { configured: true, available: true },
      },
    })

    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('Mein Overlay')).toBeInTheDocument())

    expect(screen.queryByText('Fähigkeit nicht erfüllt')).not.toBeInTheDocument()
    expect(screen.getByText(/offline_map/)).toBeInTheDocument()
  })

  it('Edit-Save with URL change sends updated_at as X-If-Match-Updated-At', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('Mein Overlay')).toBeInTheDocument())

    const rows = screen.getAllByRole('listitem')
    const customRow = rows.find(r => r.textContent?.includes('Mein Overlay'))!
    const editBtn = Array.from(customRow.querySelectorAll('button')).find(b => b.textContent?.trim() === 'Bearbeiten')!
    fireEvent.click(editBtn)

    await waitFor(() => expect(screen.getByText('Layer bearbeiten')).toBeInTheDocument())

    // Change the URL (input has a recognizable placeholder)
    const urlInput = screen.getByLabelText('URL-Vorlage (Tile-URL)')
    fireEvent.change(urlInput, { target: { value: 'https://newurl.example.com/{z}/{x}/{y}.png' } })

    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)

    await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledOnce())
    // Third argument is the updated_at for If-Match
    const [, , ifMatch] = mockPatchMapLayer.mock.calls[0] as [number, unknown, string]
    expect(ifMatch).toBe(USER_LAYER.updated_at)
  })

  it('clears an emptied attribution and zoom limit', async () => {
    mockFetchAdminMapLayers.mockResolvedValue({
      layers: [{ ...USER_LAYER, attribution: 'Example', min_zoom: 3, max_zoom: 12 }],
      system_visibility: {},
    })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    fireEvent.change(await screen.findByLabelText('Attribution'), { target: { value: '' } })
    fireEvent.input(screen.getByLabelText('Max. Zoom'), { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledOnce())
    expect(mockPatchMapLayer.mock.calls[0][1]).toEqual({ attribution: null, max_zoom: null })
  })

  it('does not offer protected system tile settings and preserves them on rename', async () => {
    mockFetchAdminMapLayers.mockResolvedValue({
      layers: [
        { ...SYSTEM_LAYER, tile_size: 512, bounds_west: 10, bounds_south: 47, bounds_east: 12, bounds_north: 48 },
      ],
      system_visibility: {},
    })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    expect(screen.queryByLabelText('Kachelgröße')).not.toBeInTheDocument()
    expect(screen.queryByLabelText(/^West/)).not.toBeInTheDocument()
    expect(screen.queryByLabelText(/^Süd/)).not.toBeInTheDocument()
    expect(screen.queryByLabelText(/^Ost/)).not.toBeInTheDocument()
    expect(screen.queryByLabelText(/^Nord/)).not.toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Renamed' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledWith(SYSTEM_LAYER.id, { name: 'Renamed' }, undefined))
  })

  it('allows tile settings for a custom raster layer', async () => {
    mockFetchAdminMapLayers.mockResolvedValue({ layers: [USER_LAYER], system_visibility: {} })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    fireEvent.change(screen.getByLabelText('Kachelgröße'), { target: { value: '512' } })
    const enter = (label: RegExp, value: string) => fireEvent.input(screen.getByLabelText(label), { target: { value } })
    enter(/^West/, '10')
    enter(/^Süd/, '47')
    enter(/^Ost/, '12')
    enter(/^Nord/, '48')
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledOnce())
    expect(mockPatchMapLayer.mock.calls[0][1]).toEqual({
      tile_size: 512,
      bounds_west: 10,
      bounds_south: 47,
      bounds_east: 12,
      bounds_north: 48,
    })
  })

  it('creates a layer with tile size and area, but not with half an area', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Regional' } })
    fireEvent.change(screen.getByLabelText('URL-Vorlage (Tile-URL)'), { target: { value: NEW_ADDRESS } })
    fireEvent.change(screen.getByLabelText('Kachelgröße'), { target: { value: '512' } })
    const enter = (label: RegExp, value: string) => fireEvent.input(screen.getByLabelText(label), { target: { value } })
    enter(/^West/, '10')
    enter(/^Süd/, '47')
    enter(/^Ost/, '12')
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    enter(/^Nord/, '48')
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockCreateMapLayer).toHaveBeenCalledOnce())
    expect(mockCreateMapLayer.mock.calls[0][0]).toMatchObject({
      tile_size: 512,
      bounds_west: 10,
      bounds_south: 47,
      bounds_east: 12,
      bounds_north: 48,
    })
  })

  it('keeps role and source of a layer, and the address of a shipped one', async () => {
    const FIXED = ['URL-Vorlage (Tile-URL)', 'Benötigt Fähigkeit']
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    const [editShipped, editCreated] = await screen.findAllByRole('button', { name: 'Bearbeiten' })

    fireEvent.click(editShipped)
    expect(await screen.findByLabelText('Quelle')).toBeDisabled()
    expect(screen.getByLabelText('Überlagerung')).toBeDisabled()
    for (const label of FIXED) expect(screen.getByLabelText(label)).toBeDisabled()
    expect(screen.getByLabelText('URL-Vorlage (Tile-URL)')).toHaveAccessibleDescription(/gehört zu Skadia/)
    expect(screen.getByRole('button', { name: 'Adresse testen' })).toBeEnabled()
    expect(screen.getByLabelText('Attribution')).toBeEnabled()
    expect(screen.getByText(/gehört zu Skadia/)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))

    fireEvent.click(editCreated)
    expect(await screen.findByLabelText('Quelle')).toBeDisabled()
    expect(screen.getByLabelText('Basiskarte')).toBeDisabled()
    for (const label of FIXED) expect(screen.getByLabelText(label)).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))

    fireEvent.click(screen.getByRole('button', { name: 'Layer hinzufügen' }))
    expect(await screen.findByLabelText('Quelle')).toBeEnabled()
    expect(screen.getByLabelText('Überlagerung')).toBeEnabled()
  })

  it('edits the shipped composite without offering a server, tile fields or zoom limits', async () => {
    const radar = {
      ...SYSTEM_LAYER,
      role: 'overlay',
      key: 'eumetnet_radar',
      source_kind: 'radar_composite',
      name: 'European rain radar',
      url_template: undefined,
    }
    mockFetchAdminMapLayers.mockResolvedValue({ ...MOCK_RESPONSE, layers: [radar] })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    expect(await screen.findByText(/Radarverbund/)).toBeVisible()
    expect(screen.queryByLabelText('Quelle')).toBeNull()
    expect(screen.queryByLabelText('URL-Vorlage (Tile-URL)')).toBeNull()
    expect(screen.queryByLabelText(/Zoom|Kachelgröße/)).toBeNull()
    expect(screen.getByLabelText('Attribution')).toBeEnabled()
    fireEvent.change(screen.getByDisplayValue('European rain radar'), { target: { value: 'Local radar' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledOnce())
    expect(mockPatchMapLayer.mock.calls[0].slice(0, 2)).toEqual([1, { name: 'Local radar' }])
  })

  it('changes the category of a shipped layer', async () => {
    const shipped = { ...SYSTEM_LAYER, category: 'topographic' }
    mockFetchAdminMapLayers.mockResolvedValue({ ...MOCK_RESPONSE, layers: [shipped] })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    expect(await screen.findByLabelText('Kategorie')).toHaveDisplayValue('Topografie')
    fireEvent.change(screen.getByLabelText('Kategorie'), { target: { value: 'relief' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledOnce())
    expect(mockPatchMapLayer.mock.calls[0].slice(0, 2)).toEqual([1, { category: 'relief' }])
  })

  it('deletes a layer only after a confirmation', async () => {
    mockFetchAdminMapLayers.mockResolvedValue({ layers: [USER_LAYER], system_visibility: {} })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Löschen' }))
    expect(await screen.findByText(/"Mein Overlay" dauerhaft gelöscht/)).toBeVisible()
    expect(mockDeleteMapLayer).not.toHaveBeenCalled()
    fireEvent.click(screen.getAllByRole('button', { name: 'Löschen' }).at(-1)!)
    await waitFor(() => expect(mockDeleteMapLayer).toHaveBeenCalledWith(USER_LAYER.id))
  })

  it('says when the order is outdated and loads the list again', async () => {
    const layers = [1, 2].map(id => ({ ...USER_LAYER, id, name: `Map ${id}`, sort_order: id }))
    mockFetchAdminMapLayers.mockResolvedValue({ layers, system_visibility: {} })
    mockBulkSortMapLayers.mockRejectedValue(new ApiError(422, 'raw answer', { error: 'item_not_found' }))
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Map 1 nach unten' }))
    expect(await screen.findByText(/^Die Reihenfolge wurde nicht gespeichert/)).toBeInTheDocument()
    expect(screen.queryByText(/raw answer/)).not.toBeInTheDocument()
    await waitFor(() => expect(mockFetchAdminMapLayers).toHaveBeenCalledTimes(2))
  })

  it('explains why a layer could not be deleted', async () => {
    mockFetchAdminMapLayers.mockResolvedValue({ layers: [USER_LAYER], system_visibility: {} })
    mockDeleteMapLayer.mockRejectedValue(new ApiError(500, 'raw answer', { detail: 'raw answer' }))
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Löschen' }))
    await screen.findByText(/dauerhaft gelöscht/)
    fireEvent.click(screen.getAllByRole('button', { name: 'Löschen' }).at(-1)!)
    expect(await screen.findByText(/^Der Layer konnte nicht gelöscht werden/)).toBeInTheDocument()
    expect(screen.queryByText(/raw answer/)).not.toBeInTheDocument()
    await waitFor(() => expect(mockFetchAdminMapLayers).toHaveBeenCalledTimes(2))
  })

  it('closes the form of a layer that somebody else has deleted', async () => {
    mockPatchMapLayer.mockRejectedValue(new ApiError(404, '', { error: 'not_found' }))
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click((await screen.findAllByRole('button', { name: 'Bearbeiten' }))[1])
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Other' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(/inzwischen gelöscht/)).toBeInTheDocument()
    expect(screen.queryByText('Layer bearbeiten')).not.toBeInTheDocument()
  })

  it('does not save a vector map without its style address', async () => {
    const vector: MapLayer = {
      ...USER_LAYER,
      source_kind: 'vector_style',
      url_template: undefined,
      style_url: 'https://tiles.example.org/style.json',
    }
    mockFetchAdminMapLayers.mockResolvedValue({ layers: [vector], system_visibility: {} })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    const address = await screen.findByLabelText('Style-URL (externe Vektorkarte)')
    fireEvent.change(address, { target: { value: ' ' } })
    expect(address).toHaveAccessibleDescription(/leer/)
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('412 response shows outdated toast and invalidates query', async () => {
    mockPatchMapLayer.mockRejectedValue(new ApiError(412, 'Precondition Failed'))

    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('Mein Overlay')).toBeInTheDocument())

    const rows = screen.getAllByRole('listitem')
    const customRow = rows.find(r => r.textContent?.includes('Mein Overlay'))!
    const editBtn = Array.from(customRow.querySelectorAll('button')).find(b => b.textContent?.trim() === 'Bearbeiten')!
    fireEvent.click(editBtn)

    await waitFor(() => expect(screen.getByText('Layer bearbeiten')).toBeInTheDocument())

    // Modify URL to trigger If-Match path
    const urlInput = screen.getByLabelText('URL-Vorlage (Tile-URL)')
    fireEvent.change(urlInput, { target: { value: 'https://changed.example.com/{z}/{x}/{y}.png' } })

    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(screen.getByText(/inzwischen geändert/)).toBeInTheDocument()
    })
  })
  it('422 https_required explains that the address needs https', async () => {
    mockCreateMapLayer.mockRejectedValue(
      new ApiError(422, '', { error: 'https_required', message: 'url_template: map layer URL must use https' }),
    )

    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('OSM Standard')).toBeInTheDocument())

    const addBtn = screen.getAllByRole('button').find(b => b.textContent === 'Layer hinzufügen')!
    fireEvent.click(addBtn)
    await waitFor(() => expect(screen.getByText('Layer hinzufügen', { selector: 'h2' })).toBeInTheDocument())
    fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Plain' } })
    fireEvent.change(screen.getByLabelText('URL-Vorlage (Tile-URL)'), { target: { value: NEW_ADDRESS } })

    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(screen.getByText('Die Adresse muss mit https:// beginnen')).toBeInTheDocument()
    })
  })

  it('explains an unusable or missing address and does not save it', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: 'Plain' } })
    const address = screen.getByLabelText('URL-Vorlage (Tile-URL)')
    const save = screen.getByRole('button', { name: 'Speichern' })
    expect(save).toBeDisabled()

    fireEvent.change(address, { target: { value: 'https://tiles.example.org/{z}/{x}/{y}/{-y}.png' } })
    fireEvent.blur(address)
    expect(address).toHaveAccessibleDescription(/auf mehrere Arten/)
    expect(save).toBeDisabled()

    fireEvent.change(address, { target: { value: NEW_ADDRESS } })
    expect(address).toBeValid()
    expect(save).toBeEnabled()
  })

  it('keeps a stored address of the older form editable', async () => {
    const older = 'https://{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png'
    mockFetchAdminMapLayers.mockResolvedValue({
      layers: [{ ...USER_LAYER, url_template: older }],
      system_visibility: {},
    })
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: 'Renamed' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledWith(USER_LAYER.id, { name: 'Renamed' }, undefined))
  })

  it('marks a stored layer with a plain http address', async () => {
    mockFetchAdminMapLayers.mockResolvedValue({
      layers: [SYSTEM_LAYER, { ...USER_LAYER, url_template: 'http://overlay.example.com/{z}/{x}/{y}.png' }],
      system_visibility: {},
    })

    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('Mein Overlay')).toBeInTheDocument())

    const badges = screen.getAllByText('Braucht https-Adresse')
    expect(badges).toHaveLength(1)
    expect(badges[0].closest('li')?.textContent).toContain('Mein Overlay')
    // Screen readers get the explanation with the badge, not only as a tooltip.
    expect(badges[0].querySelector('.sr-only')).toHaveTextContent('https://')
  })

  it('requires a nonblank external style address before saving', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: 'Vector map' } })
    const source = screen
      .getAllByRole('combobox')
      .find(element => element.querySelector('option[value="vector_style"]'))!
    fireEvent.change(source, { target: { value: 'vector_style' } })
    const address = screen.getByLabelText('Style-URL (externe Vektorkarte)')
    const save = screen.getByRole('button', { name: 'Speichern' })
    expect(address).toBeRequired()
    expect(address).toHaveAccessibleDescription('URL darf nicht leer sein.')
    expect(save).toBeDisabled()
    fireEvent.change(address, { target: { value: '   ' } })
    fireEvent.click(save)
    expect(mockCreateMapLayer).not.toHaveBeenCalled()
    fireEvent.change(address, { target: { value: 'https://maps.example.org/style.json' } })
    expect(save).toBeEnabled()
    fireEvent.click(save)
    await waitFor(() =>
      expect(mockCreateMapLayer).toHaveBeenCalledWith(
        expect.objectContaining({
          source_kind: 'vector_style',
          style_url: 'https://maps.example.org/style.json',
        }),
      ),
    )
  })

  it.each([false, true])(
    'preserves hidden vector attribution and zoom values when renaming (temporary source change: %s)',
    async switchSource => {
      mockFetchAdminMapLayers.mockResolvedValue({
        layers: [
          {
            ...USER_LAYER,
            source_kind: 'vector_style',
            url_template: undefined,
            style_url: 'https://maps.example.org/style.json',
            attribution: 'Stored credit',
            min_zoom: 18,
            max_zoom: 3,
          },
        ],
        system_visibility: {},
      })
      render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
      if (switchSource) {
        const source = screen
          .getAllByRole('combobox')
          .find(element => element.querySelector('option[value="vector_style"]'))!
        fireEvent.change(source, { target: { value: 'raster_tiles' } })
        fireEvent.input(screen.getByLabelText('Min. Zoom'), { target: { value: '19' } })
        fireEvent.input(screen.getByLabelText('Max. Zoom'), { target: { value: '2' } })
        fireEvent.change(screen.getByLabelText('Attribution'), { target: { value: 'x'.repeat(501) } })
        fireEvent.change(source, { target: { value: 'vector_style' } })
      }
      expect(screen.queryByLabelText('Attribution')).not.toBeInTheDocument()
      expect(screen.queryByLabelText('Min. Zoom')).not.toBeInTheDocument()
      expect(screen.queryByLabelText('Max. Zoom')).not.toBeInTheDocument()
      const address = screen.getByLabelText('Style-URL (externe Vektorkarte)')
      fireEvent.change(address, { target: { value: '' } })
      expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
      fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
      expect(mockPatchMapLayer).not.toHaveBeenCalled()
      fireEvent.change(address, { target: { value: 'https://maps.example.org/style.json' } })
      fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Renamed' } })
      fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(mockPatchMapLayer).toHaveBeenCalledWith(USER_LAYER.id, { name: 'Renamed' }, undefined))
    },
  )

  it('keeps the addresses when the kind of source changes', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(screen.getByLabelText('URL-Vorlage (Tile-URL)'), { target: { value: NEW_ADDRESS } })
    const source = screen.getByLabelText('Quelle')
    fireEvent.change(source, { target: { value: 'vector_style' } })
    fireEvent.change(source, { target: { value: 'raster_tiles' } })
    expect(screen.getByLabelText('URL-Vorlage (Tile-URL)')).toHaveValue(NEW_ADDRESS)
  })

  it('keeps offline attribution and zoom fields but omits an external style address', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: 'Offline map' } })
    const source = screen
      .getAllByRole('combobox')
      .find(element => element.querySelector('option[value="protomaps_offline"]'))!
    fireEvent.change(source, { target: { value: 'vector_style' } })
    fireEvent.change(screen.getByLabelText('Style-URL (externe Vektorkarte)'), {
      target: { value: 'https://maps.example.org/style.json' },
    })
    fireEvent.change(source, { target: { value: 'protomaps_offline' } })
    expect(screen.queryByLabelText('Style-URL (externe Vektorkarte)')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Min. Zoom')).toBeInTheDocument()
    expect(screen.getByLabelText('Max. Zoom')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Attribution'), { target: { value: 'Offline credit' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mockCreateMapLayer).toHaveBeenCalledWith(
        expect.objectContaining({
          source_kind: 'protomaps_offline',
          attribution: 'Offline credit',
          style_url: undefined,
        }),
      ),
    )
  })

  it('shows the localized host resolution failure instead of the server message', async () => {
    mockCreateMapLayer.mockRejectedValue(
      new ApiError(422, 'internal resolver detail', {
        error: 'host_resolution_failed',
        message: 'internal resolver detail',
      }),
    )
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: 'Map' } })
    fireEvent.change(screen.getByLabelText('URL-Vorlage (Tile-URL)'), { target: { value: NEW_ADDRESS } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(
      await screen.findByText(
        'Der Kartenserver konnte nicht gefunden werden. Prüfe die Adresse oder versuche es später erneut.',
      ),
    ).toBeInTheDocument()
    expect(screen.queryByText('internal resolver detail')).not.toBeInTheDocument()
  })

  it('shows a neutral text instead of an unknown answer', async () => {
    mockPatchMapLayer.mockRejectedValue(new ApiError(500, 'raw answer', { detail: 'raw answer' }))
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click((await screen.findAllByRole('button', { name: 'Bearbeiten' }))[1])
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Other' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(/^Der Layer konnte nicht gespeichert werden/)).toBeInTheDocument()
    expect(screen.queryByText(/raw answer/)).not.toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('Other')
  })

  it('does not send edited raster metadata when creating an external vector style', async () => {
    render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Vector map' } })
    fireEvent.input(screen.getByLabelText('Min. Zoom'), { target: { value: '18' } })
    fireEvent.input(screen.getByLabelText('Max. Zoom'), { target: { value: '3' } })
    fireEvent.change(screen.getByLabelText('Attribution'), { target: { value: 'x'.repeat(501) } })
    const source = screen
      .getAllByRole('combobox')
      .find(element => element.querySelector('option[value="vector_style"]'))!
    fireEvent.change(source, { target: { value: 'vector_style' } })
    fireEvent.change(screen.getByLabelText('Style-URL (externe Vektorkarte)'), {
      target: { value: 'https://maps.example.org/style.json' },
    })
    const save = screen.getByRole('button', { name: 'Speichern' })
    expect(save).toBeEnabled()
    fireEvent.click(save)
    await waitFor(() =>
      expect(mockCreateMapLayer).toHaveBeenCalledWith(
        expect.objectContaining({
          source_kind: 'vector_style',
          attribution: null,
          min_zoom: null,
          max_zoom: null,
        }),
      ),
    )
  })

  describe('loading through the Skadia server', () => {
    const PLAIN_ADDRESS = 'http://maps.example.org/{z}/{x}/{y}.png'
    const PROXIED_LAYER: MapLayer = {
      ...USER_LAYER,
      url_template: PLAIN_ADDRESS,
      proxy_through_backend: true,
      tile_version: 'abc',
    }
    const choice = () => screen.getByRole('checkbox', { name: 'Über Skadia laden' })
    const save = () => screen.getByRole('button', { name: 'Speichern' })
    const testButton = () => screen.getByRole('button', { name: 'Adresse testen' })

    async function edit(layer: MapLayer) {
      mockFetchAdminMapLayers.mockResolvedValue({ layers: [layer], system_visibility: {} })
      render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
      await screen.findByLabelText('URL-Vorlage (Tile-URL)')
    }

    it('is off for a new map and lets it use http', async () => {
      render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
      fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Home' } })
      const address = screen.getByLabelText('URL-Vorlage (Tile-URL)')
      fireEvent.change(address, { target: { value: PLAIN_ADDRESS } })
      fireEvent.blur(address)
      expect(choice()).not.toBeChecked()
      expect(choice()).toHaveAccessibleDescription(/MAP_PROXY_ALLOWED_ENDPOINTS/)
      expect(address).toHaveAccessibleDescription(/Schalte „Über Skadia laden“ ein/)
      expect(save()).toBeDisabled()

      fireEvent.click(choice())
      expect(address).toBeValid()
      expect(testButton()).toBeDisabled()
      fireEvent.click(save())
      await waitFor(() => expect(mockCreateMapLayer).toHaveBeenCalledOnce())
      expect(mockCreateMapLayer.mock.calls[0][0]).toMatchObject({
        url_template: PLAIN_ADDRESS,
        proxy_through_backend: true,
      })
    })

    it('is not sent for a vector map', async () => {
      render(<MapLayersAdminSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
      fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Vector' } })
      fireEvent.click(choice())
      fireEvent.change(screen.getByLabelText('Quelle'), { target: { value: 'vector_style' } })
      expect(screen.queryByRole('checkbox', { name: 'Über Skadia laden' })).toBeNull()
      fireEvent.change(screen.getByLabelText(/Style-URL/), { target: { value: 'https://maps.example.org/style.json' } })
      fireEvent.click(save())
      await waitFor(() => expect(mockCreateMapLayer).toHaveBeenCalledOnce())
      expect(mockCreateMapLayer.mock.calls[0][0]).toMatchObject({ proxy_through_backend: false })
    })

    it('is changed only in the version of the layer the form shows', async () => {
      await edit(USER_LAYER)
      fireEvent.click(choice())
      fireEvent.click(save())
      await waitFor(() =>
        expect(mockPatchMapLayer).toHaveBeenCalledExactlyOnceWith(
          USER_LAYER.id,
          { proxy_through_backend: true },
          USER_LAYER.updated_at,
        ),
      )
    })

    it('cannot be switched off for an address that needs it', async () => {
      await edit(PROXIED_LAYER)
      expect(screen.queryByText('Braucht https-Adresse')).toBeNull()
      expect(choice()).toBeChecked()
      fireEvent.click(choice())
      expect(screen.getByLabelText('URL-Vorlage (Tile-URL)')).toBeInvalid()
      expect(save()).toBeDisabled()
    })

    it('is tested as it is stored', async () => {
      await edit(PROXIED_LAYER)
      expect(testButton()).toBeEnabled()
      fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Renamed' } })
      expect(testButton()).toBeDisabled()
      expect(testButton()).toHaveAccessibleDescription(/Speichere sie zuerst/)
    })

    it('cannot be tested while the map is off', async () => {
      await edit({ ...PROXIED_LAYER, enabled: false })
      expect(testButton()).toBeDisabled()
    })

    it('sends a key only to the version of the layer the form shows', async () => {
      await edit(PROXIED_LAYER)
      fireEvent.change(screen.getByLabelText('Header für den Schlüssel (optional)'), {
        target: { value: 'Authorization' },
      })
      expect(save()).toBeDisabled()
      fireEvent.change(screen.getByLabelText('Schlüssel'), { target: { value: 'Bearer 1' } })
      fireEvent.click(save())
      await waitFor(() =>
        expect(mockPatchMapLayer).toHaveBeenCalledExactlyOnceWith(
          USER_LAYER.id,
          { auth_header: 'Authorization', auth_secret: 'Bearer 1', url_template: PLAIN_ADDRESS, time_mode: 'none' },
          USER_LAYER.updated_at,
        ),
      )
    })

    it('deletes the key and turns the map off, in the version the form shows', async () => {
      await edit({ ...PROXIED_LAYER, auth_header: 'Authorization', has_secret: true })
      fireEvent.click(screen.getByRole('button', { name: 'Schlüssel löschen' }))
      fireEvent.click(save())
      await waitFor(() =>
        expect(mockPatchMapLayer).toHaveBeenCalledExactlyOnceWith(
          USER_LAYER.id,
          { auth_secret: null, enabled: false },
          USER_LAYER.updated_at,
        ),
      )
    })

    it('can be saved without the key while the map is off', async () => {
      await edit(PROXIED_LAYER)
      fireEvent.change(screen.getByLabelText('Header für den Schlüssel (optional)'), {
        target: { value: 'X-Api-Key' },
      })
      fireEvent.click(screen.getByRole('checkbox', { name: 'Aktiviert' }))
      expect(save()).toBeEnabled()
    })

    it('is fixed for a shipped map', async () => {
      await edit(SYSTEM_LAYER)
      expect(choice()).toBeDisabled()
      expect(choice()).toHaveAccessibleDescription(/gehört zu Skadia/)
      expect(screen.queryByLabelText('Header für den Schlüssel (optional)')).toBeNull()
    })

    it('explains a server that is not allowed', async () => {
      mockPatchMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'proxy_target_not_allowed' }))
      await edit(USER_LAYER)
      fireEvent.click(choice())
      fireEvent.click(save())
      expect(await screen.findByText(/darf von diesem Server nicht laden/)).toBeInTheDocument()
    })

    it('explains a server that is never allowed', async () => {
      mockPatchMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'proxy_target_blocked' }))
      await edit(USER_LAYER)
      fireEvent.click(choice())
      fireEvent.click(save())
      expect(await screen.findByText(/lädt nie vom eigenen Rechner/)).toBeInTheDocument()
    })

    it('is suggested for a name in the home network', async () => {
      mockPatchMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'proxy_required' }))
      await edit(USER_LAYER)
      fireEvent.change(screen.getByLabelText('URL-Vorlage (Tile-URL)'), { target: { value: NEW_ADDRESS } })
      fireEvent.click(save())
      expect(await screen.findByText(/Schalte „Über Skadia laden“ ein/)).toBeInTheDocument()
    })
  })
})
