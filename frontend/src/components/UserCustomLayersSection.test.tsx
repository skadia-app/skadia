// Tests for UserCustomLayersSection
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'
import { UserCustomLayersSection } from './UserCustomLayersSection'
import type { UserMapLayer } from '@/api/mapLayers'
import { ApiError } from '@/api/client'
import { findMapLayerTemplate } from '@/lib/mapLayerTemplates'
import { wms130 } from '@/test/wmsService'
import { tileGrid, tileLayer, tileTemplate, wmts } from '@/test/wmtsService'

// ── Mocks ─────────────────────────────────────────────────────────────────────

const mockFetchUserMapLayers = vi.fn()
const mockCreateUserMapLayer = vi.fn()
const mockPatchUserMapLayer = vi.fn()
const mockDeleteUserMapLayer = vi.fn()
const mockBulkSortUserMapLayers = vi.fn()
const mockGetAdminSettings = vi.fn()

vi.mock('@/api/mapLayers', async () => {
  const actual = await vi.importActual<typeof import('@/api/mapLayers')>('@/api/mapLayers')
  return {
    ...actual,
    fetchUserMapLayers: (...args: unknown[]) => mockFetchUserMapLayers(...args),
    createUserMapLayer: (...args: unknown[]) => mockCreateUserMapLayer(...args),
    patchUserMapLayer: (...args: unknown[]) => mockPatchUserMapLayer(...args),
    deleteUserMapLayer: (...args: unknown[]) => mockDeleteUserMapLayer(...args),
    bulkSortUserMapLayers: (...args: unknown[]) => mockBulkSortUserMapLayers(...args),
  }
})

vi.mock('@/hooks/useAccountMapViewport', () => ({ useAccountMapViewport: () => true }))

vi.mock('@/providers/UserProvider', () => ({
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => 'user-1',
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: (...args: unknown[]) => mockGetAdminSettings(...args),
}))

// ── Fixtures ─────────────────────────────────────────────────────────────────

function makeLayer(id: number, name: string): UserMapLayer {
  return {
    id,
    name,
    role: 'overlay',
    source_kind: 'raster_tiles',
    url_template: `https://tile-${id}.example.com/{z}/{x}/{y}.png`,
    default_opacity: 1,
    enabled: true,
    sort_order: id,
    proxy_through_backend: false,
    created_at: '2025-01-01T00:00:00Z',
    updated_at: '2025-01-01T00:00:00Z',
  }
}

const BAVARIA_AERIAL = 'https://wmtsod1.bayernwolke.de/wmts/by_dop/smerc/{z}/{x}/{y}'

const ADMIN_SETTINGS_50 = {
  library: {
    user_map_layer_limit: { value: '50', source: 'default' },
  },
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
          {/* ToastContainer renders toast text into the DOM for assertion */}
          <ToastContainer />
        </QueryClientProvider>
      </ToastProvider>
    )
  }
  return Wrapper
}

// ── Tests ─────────────────────────────────────────────────────────────────────

describe('UserCustomLayersSection', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockGetAdminSettings.mockResolvedValue(ADMIN_SETTINGS_50)
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(1, 'Layer A'), makeLayer(2, 'Layer B')])
    mockCreateUserMapLayer.mockResolvedValue(makeLayer(3, 'Neu'))
    mockPatchUserMapLayer.mockResolvedValue(undefined)
    mockDeleteUserMapLayer.mockResolvedValue(undefined)
    mockBulkSortUserMapLayers.mockResolvedValue(undefined)
  })

  it('renders layer list', async () => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('Layer A')).toBeInTheDocument())
    expect(screen.getByText('Layer B')).toBeInTheDocument()
  })

  it('changes the order of layers that share a position', async () => {
    const layers = [3, 1, 2].map(id => ({ ...makeLayer(id, `Layer ${id}`), sort_order: 0 }))
    mockFetchUserMapLayers.mockResolvedValue(layers)
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    const first = await screen.findByRole('button', { name: 'Layer 1 nach oben' })
    const last = screen.getByRole('button', { name: 'Layer 3 nach unten' })
    for (const button of [first, last]) {
      expect(button).toHaveAttribute('aria-disabled', 'true')
      fireEvent.click(button)
    }
    expect(mockBulkSortUserMapLayers).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Layer 1 nach unten' }))
    await waitFor(() => expect(mockBulkSortUserMapLayers).toHaveBeenCalledOnce())
    expect(mockBulkSortUserMapLayers.mock.calls[0][0]).toEqual([
      { id: 1, sort_order: 1 },
      { id: 3, sort_order: 2 },
    ])
  })

  it('says when an order could not be saved', async () => {
    mockBulkSortUserMapLayers.mockRejectedValue(new Error('no connection'))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer A nach unten' }))
    expect(await screen.findByText(/^Die Reihenfolge konnte nicht gespeichert werden/)).toBeInTheDocument()
    expect(screen.queryByText('no connection')).not.toBeInTheDocument()
  })

  it('says when a layer is already deleted and loads the list again', async () => {
    mockDeleteUserMapLayer.mockRejectedValue(new ApiError(404, 'raw answer', { error: 'not_found' }))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click((await screen.findAllByRole('button', { name: 'Löschen' }))[0])
    await screen.findByText(/dauerhaft gelöscht/)
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(2, 'Layer B')])
    fireEvent.click(screen.getAllByRole('button', { name: 'Löschen' }).at(-1)!)
    expect(await screen.findByText('Der Layer wurde inzwischen gelöscht.')).toBeInTheDocument()
    expect(screen.queryByText(/raw answer/)).not.toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('Layer A')).not.toBeInTheDocument())
  })

  describe('with several categories', () => {
    beforeEach(() => {
      const categories = ['nature', 'weather', 'nature'] as const
      mockFetchUserMapLayers.mockResolvedValue(
        categories.map((category, i) => ({ ...makeLayer(i + 1, `Layer ${i + 1}`), category })),
      )
    })
    const move = async (name: string) => {
      render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name }))
      await waitFor(() => expect(mockBulkSortUserMapLayers).toHaveBeenCalledOnce())
      return mockBulkSortUserMapLayers.mock.calls[0][0]
    }

    it('lists the layers of a category together', async () => {
      render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
      const nature = within(await screen.findByRole('list', { name: 'Natur' }))
      expect(nature.getAllByRole('listitem').map(item => item.textContent)).toEqual([
        expect.stringContaining('Layer 1'),
        expect.stringContaining('Layer 3'),
      ])
      // Nothing to change places with.
      expect(within(screen.getByRole('list', { name: 'Wetter' })).queryByRole('button', { name: /nach/ })).toBeNull()
      expect(screen.getByRole('button', { name: 'Kategorie Natur nach oben' })).toHaveAttribute('aria-disabled', 'true')
    })

    it('moves a layer within its category', async () => {
      expect(await move('Layer 3 nach oben')).toEqual([
        { id: 3, sort_order: 1 },
        { id: 1, sort_order: 3 },
      ])
    })

    it('moves a category with its layers', async () => {
      expect(await move('Kategorie Wetter nach oben')).toEqual([
        { id: 2, sort_order: 1 },
        { id: 1, sort_order: 2 },
      ])
    })
  })

  it('changes only the category of a layer', async () => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click((await screen.findAllByRole('button', { name: 'Bearbeiten' }))[0])
    expect(screen.getByLabelText('Kategorie')).toHaveDisplayValue('Sonstiges')
    fireEvent.change(screen.getByLabelText('Kategorie'), { target: { value: 'hazards' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchUserMapLayer).toHaveBeenCalledExactlyOnceWith(1, { category: 'hazards' }))
  })

  it('displays used / max count (49/50 OK — button enabled)', async () => {
    // 49 layers
    mockFetchUserMapLayers.mockResolvedValue(Array.from({ length: 49 }, (_, i) => makeLayer(i + 1, `L${i + 1}`)))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText(/49 \/ 50 verwendet/)).toBeInTheDocument())
    expect(screen.getByRole('button', { name: /Layer hinzufügen/ })).not.toBeDisabled()
  })

  it('at limit (50/50) → Add button is disabled', async () => {
    mockFetchUserMapLayers.mockResolvedValue(Array.from({ length: 50 }, (_, i) => makeLayer(i + 1, `L${i + 1}`)))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText(/50 \/ 50 verwendet/)).toBeInTheDocument())
    expect(screen.getByRole('button', { name: /Layer hinzufügen/ })).toBeDisabled()
  })

  it('Add happy path calls createUserMapLayer', async () => {
    mockFetchUserMapLayers.mockResolvedValue([])
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => screen.getByRole('button', { name: /Layer hinzufügen/ }))

    fireEvent.click(screen.getByRole('button', { name: /Layer hinzufügen/ }))
    await waitFor(() => expect(screen.getByText('Layer hinzufügen', { selector: 'h2' })).toBeInTheDocument())

    fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Test Layer' } })
    fireEvent.change(screen.getByLabelText(/URL/), {
      target: { value: 'https://tiles.example.com/{z}/{x}/{y}.png' },
    })

    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)
    await waitFor(() => expect(mockCreateUserMapLayer).toHaveBeenCalledOnce())
    const body = mockCreateUserMapLayer.mock.calls[0][0] as Partial<UserMapLayer>
    expect(body.name).toBe('Test Layer')
  })

  it('Delete happy path calls deleteUserMapLayer', async () => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => expect(screen.getByText('Layer A')).toBeInTheDocument())

    const rows = screen.getAllByRole('listitem')
    const rowA = rows.find(r => r.textContent?.includes('Layer A'))!
    const deleteBtnInRow = Array.from(rowA.querySelectorAll('button')).find(b => b.textContent?.trim() === 'Löschen')!
    fireEvent.click(deleteBtnInRow)

    await waitFor(() => screen.getByText(/dauerhaft gelöscht/))
    // Click the confirm button in the modal (also labeled "Löschen")
    const confirmBtns = screen.getAllByRole('button', { name: /Löschen/ })
    fireEvent.click(confirmBtns[confirmBtns.length - 1])
    await waitFor(() => {
      expect(mockDeleteUserMapLayer).toHaveBeenCalled()
      expect(mockDeleteUserMapLayer.mock.calls[0][0]).toBe(1)
    })
  })

  it('fills a new layer from a template and stores it as an ordinary layer', async () => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Layer hinzufügen/ }))
    fireEvent.change(screen.getByLabelText('Aus Vorlage (optional)'), { target: { value: 'bavariaAerial' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(mockCreateUserMapLayer).toHaveBeenCalledOnce())
    expect(mockCreateUserMapLayer.mock.calls[0][0]).toEqual({
      ...findMapLayerTemplate({ source_kind: 'raster_tiles', url_template: BAVARIA_AERIAL })?.layer,
      category: 'aerial',
      time_mode: 'none',
      // After both existing ones.
      sort_order: 3,
      proxy_through_backend: false,
      auth_header: null,
      name: 'Luftbild Bayern',
      source_kind: 'raster_tiles',
      style_url: undefined,
      enabled: true,
    })
  })

  it.each([
    {
      control: 'checkbox',
      service: wms130({ layers: '<Layer><Name>relief</Name><Title>Relief</Title><CRS>EPSG:3857</CRS></Layer>' }),
      name: 'Relief',
      address: /^https:\/\/maps\.example\.org\/wms\?SERVICE=WMS&.*&LAYERS=relief&STYLES=&/,
      attribution: 'Karten von Beispielland',
      size: 512,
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
      size: 256,
    },
  ])(
    'stores a chosen layer of a map service without further changes (%#)',
    async ({ control, service, name, address, attribution, size }) => {
      vi.stubGlobal('fetch', () => Promise.resolve(new Response(service)))
      render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: /Layer hinzufügen/ }))
      fireEvent.click(screen.getByText(/^Kartendienst durchsuchen/))
      fireEvent.change(screen.getByLabelText('Adresse des Dienstes'), {
        target: { value: 'https://maps.example.org/wms' },
      })
      fireEvent.click(screen.getByRole('button', { name: 'Ebenen anzeigen', hidden: true }))
      fireEvent.click(await screen.findByRole(control, { name: /^(?:Relief|Karte relief)/, hidden: true }))
      fireEvent.click(screen.getByRole('button', { name: 'Felder ausfüllen', hidden: true }))
      fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
      vi.unstubAllGlobals()

      await waitFor(() => expect(mockCreateUserMapLayer).toHaveBeenCalledOnce())
      expect(mockCreateUserMapLayer.mock.calls[0][0]).toMatchObject({
        name,
        role: 'overlay',
        url_template: expect.stringMatching(address),
        attribution,
        tile_size: size,
        enabled: true,
      })
    },
  )

  it.each([
    [
      'adding',
      async () => {
        fireEvent.click(await screen.findByRole('button', { name: /Layer hinzufügen/ }))
        fireEvent.change(screen.getByLabelText('Aus Vorlage (optional)'), { target: { value: 'bavariaAerial' } })
        fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
      },
    ],
    [
      'changing',
      async () => {
        fireEvent.click((await screen.findAllByRole('button', { name: 'Bearbeiten' }))[0])
        fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Renamed' } })
        fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
      },
    ],
    [
      'deleting',
      async () => {
        fireEvent.click((await screen.findAllByRole('button', { name: 'Löschen' }))[0])
        fireEvent.click(screen.getAllByRole('button', { name: 'Löschen' }).at(-1)!)
      },
    ],
  ])('reloads the list once after %s a layer', async (_name, act) => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await act()
    // The dialog closes and the message appears after the answer.
    expect(await screen.findByText(/^Layer (?:hinzugefügt|gespeichert|gelöscht)$/)).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await new Promise(resolve => setTimeout(resolve, 20))
    expect(mockFetchUserMapLayers).toHaveBeenCalledTimes(2)
  })

  it('empties the address for another kind of source and marks a missing style address', async () => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click((await screen.findAllByRole('button', { name: 'Bearbeiten' }))[0])
    const source = screen.getByLabelText('Format')
    fireEvent.change(source, { target: { value: 'vector_style' } })
    const address = screen.getByLabelText('Style-URL')
    expect(address).toHaveAttribute('aria-invalid', 'true')
    expect(address).toHaveAccessibleDescription(/URL darf nicht leer sein/)
    fireEvent.change(address, { target: { value: 'https://maps.example.org/style.json' } })
    expect(address).toHaveAttribute('aria-invalid', 'false')
    expect(address).not.toHaveAccessibleDescription(/leer/)
    fireEvent.change(source, { target: { value: 'raster_tiles' } })
    expect(screen.getByLabelText(/URL/)).toHaveValue('')
    expect(screen.getByRole('slider', { name: /^Standard-Deckkraft/ })).toBeInTheDocument()
  })

  it('offers templates only for new layers', async () => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click((await screen.findAllByRole('button', { name: 'Bearbeiten' }))[0])
    expect(screen.getByLabelText('Name')).toHaveValue('Layer A')
    expect(screen.queryByLabelText('Aus Vorlage (optional)')).not.toBeInTheDocument()
    expect(screen.queryByText(/^Kartendienst durchsuchen/)).not.toBeInTheDocument()
  })

  it('409 duplicate name shows toast', async () => {
    mockFetchUserMapLayers.mockResolvedValue([])
    mockCreateUserMapLayer.mockRejectedValue(new ApiError(409, '', { error: 'duplicate_name' }))

    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => screen.getByRole('button', { name: /Layer hinzufügen/ }))

    fireEvent.click(screen.getByRole('button', { name: /Layer hinzufügen/ }))
    await waitFor(() => screen.getByText('Layer hinzufügen', { selector: 'h2' }))

    fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Dup' } })
    fireEvent.change(screen.getByLabelText(/URL/), {
      target: { value: 'https://dup.example.com/{z}/{x}/{y}.png' },
    })
    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(screen.getByText(/Name bereits vergeben/)).toBeInTheDocument()
    })
  })

  it('422 proxy_required suggests to load through Skadia', async () => {
    mockFetchUserMapLayers.mockResolvedValue([])
    mockCreateUserMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'proxy_required' }))

    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => screen.getByRole('button', { name: /Layer hinzufügen/ }))

    fireEvent.click(screen.getByRole('button', { name: /Layer hinzufügen/ }))
    await waitFor(() => screen.getByText('Layer hinzufügen', { selector: 'h2' }))

    fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Internal' } })
    fireEvent.change(screen.getByLabelText(/URL/), {
      target: { value: 'https://192.168.1.1/{z}/{x}/{y}.png' },
    })
    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(screen.getByText(/Schalte „Über Skadia laden“ ein/)).toBeInTheDocument()
    })
  })
  it('explains a private style address, which Skadia cannot load', async () => {
    mockFetchUserMapLayers.mockResolvedValue([])
    mockCreateUserMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'private_address_blocked' }))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Layer hinzufügen/ }))
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Internal' } })
    fireEvent.change(screen.getByLabelText('Format'), { target: { value: 'vector_style' } })
    expect(screen.queryByRole('checkbox', { name: 'Über Skadia laden' })).not.toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Style-URL'), { target: { value: 'https://192.168.1.1/style.json' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText('Private Adressen sind nicht erlaubt')).toBeInTheDocument()
  })

  describe('loading through the Skadia server', () => {
    const PROXIED: UserMapLayer = {
      ...makeLayer(1, 'Layer A'),
      url_template: 'http://maps.example.org/{z}/{x}/{y}.png',
      proxy_through_backend: true,
      tile_version: 'abc',
    }
    const choice = () => screen.getByRole('checkbox', { name: 'Über Skadia laden' })
    const save = () => screen.getByRole('button', { name: 'Speichern' })
    const testButton = () => screen.getByRole('button', { name: 'Adresse testen' })

    async function edit(layer: UserMapLayer) {
      mockFetchUserMapLayers.mockResolvedValue([layer])
      render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
      await screen.findByLabelText('Name')
    }

    it('is chosen for a new map with http', async () => {
      mockFetchUserMapLayers.mockResolvedValue([])
      render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: /Layer hinzufügen/ }))
      fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Home' } })
      fireEvent.change(screen.getByLabelText(/URL/), { target: { value: PROXIED.url_template } })
      expect(save()).toBeDisabled()
      expect(screen.getByText(/direkt von deinem Browser/)).toBeInTheDocument()

      fireEvent.click(choice())
      expect(choice()).toHaveAccessibleDescription(/Ein Administrator muss den Server .*MAP_PROXY_ALLOWED_ENDPOINTS/)
      expect(screen.getByText(/sieht die IP-Adresse des Skadia-Servers/)).toBeInTheDocument()
      expect(testButton()).toBeDisabled()
      fireEvent.click(save())
      await waitFor(() => expect(mockCreateUserMapLayer).toHaveBeenCalledOnce())
      expect(mockCreateUserMapLayer.mock.calls[0][0]).toMatchObject({
        url_template: PROXIED.url_template,
        proxy_through_backend: true,
      })
    })

    it('cannot be switched off for a map with http', async () => {
      await edit(PROXIED)
      expect(testButton()).toBeEnabled()
      expect(save()).toBeEnabled()
      fireEvent.click(choice())
      expect(screen.getByLabelText(/URL/)).toHaveAccessibleDescription(/Schalte „Über Skadia laden“ ein/)
      expect(save()).toBeDisabled()
    })

    it('sends only the choice', async () => {
      await edit(makeLayer(1, 'Layer A'))
      fireEvent.click(choice())
      fireEvent.click(save())
      await waitFor(() => expect(mockPatchUserMapLayer).toHaveBeenCalledWith(1, { proxy_through_backend: true }))
    })

    it('is refused with a reason for a map with a choice of times', async () => {
      const url_template = 'https://maps.example.org/wms?TIME={time}&BBOX={bbox-epsg-3857}'
      await edit({ ...makeLayer(1, 'Layer A'), role: 'overlay', time_mode: 'wms', url_template })
      expect(screen.queryByText(/^Eine Zeitauswahl mit {time}/)).not.toBeInTheDocument()
      fireEvent.click(choice())
      expect(screen.getByText(/^Eine Zeitauswahl mit {time}/)).toBeInTheDocument()
      expect(save()).toBeDisabled()
      fireEvent.click(choice())
      expect(screen.queryByText(/^Eine Zeitauswahl mit {time}/)).not.toBeInTheDocument()
      expect(save()).toBeEnabled()
    })

    it('explains a server that is not opened', async () => {
      mockPatchUserMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'proxy_target_not_allowed' }))
      await edit(makeLayer(1, 'Layer A'))
      fireEvent.click(choice())
      fireEvent.click(save())
      expect(await screen.findByText(/Ein Administrator muss ihn in die Umgebungsvariable/)).toBeInTheDocument()
    })
  })

  describe('with a key for the map server', () => {
    const KEYED: UserMapLayer = {
      ...makeLayer(1, 'Layer A'),
      proxy_through_backend: true,
      tile_version: 'abc',
      auth_header: 'X-Api-Key',
      has_secret: true,
    }
    const header = () => screen.queryByLabelText('Header für den Schlüssel (optional)')
    const key = () => screen.queryByLabelText('Schlüssel')
    const choice = () => screen.getByRole('checkbox', { name: 'Über Skadia laden' })
    const save = () => screen.getByRole('button', { name: 'Speichern' })

    async function open(layer: UserMapLayer | null) {
      mockFetchUserMapLayers.mockResolvedValue(layer ? [layer] : [])
      render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: layer ? 'Bearbeiten' : /Layer hinzufügen/ }))
      await screen.findByLabelText('Name')
    }

    it('asks for the key of an address with {secret}, only when Skadia loads the map', async () => {
      await open(null)
      fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Contours' } })
      const address = screen.getByLabelText(/URL/)
      fireEvent.change(address, { target: { value: 'https://maps.example.org/{z}/{x}/{y}.png?key={secret}' } })
      fireEvent.blur(address)
      expect(address).toHaveAccessibleDescription(/kann nur Skadia einsetzen/)
      expect(header()).toBeNull()
      expect(key()).toBeNull()

      fireEvent.click(choice())
      expect(header()).toBeNull()
      expect(key()).toHaveAccessibleDescription(/Ohne ihn kann die Karte nicht eingeschaltet sein/)
      expect(key()).toHaveAccessibleDescription(/nicht aus einer fertigen Adresse/)
      expect(key()).toHaveAttribute('aria-invalid', 'false')
      expect(save()).toBeDisabled()
      expect(key()).toHaveAttribute('type', 'password')
      fireEvent.change(key()!, { target: { value: 'k-1 ' } })
      fireEvent.blur(key()!)
      expect(key()).toHaveAttribute('aria-invalid', 'true')
      expect(key()).toHaveAccessibleDescription(/am Anfang und Ende keine Leerzeichen/)
      expect(save()).toBeDisabled()
      fireEvent.change(key()!, { target: { value: 'k-1' } })
      fireEvent.click(save())
      await waitFor(() => expect(mockCreateUserMapLayer).toHaveBeenCalledOnce())
      expect(mockCreateUserMapLayer.mock.calls[0][0]).toMatchObject({
        url_template: 'https://maps.example.org/{z}/{x}/{y}.png?key={secret}',
        auth_header: null,
        auth_secret: 'k-1',
        proxy_through_backend: true,
      })
    })

    it('keeps the stored key, which the form does not know', async () => {
      await open(KEYED)
      expect(header()).toHaveValue('X-Api-Key')
      expect(key()).toHaveValue('')
      expect(key()).toHaveAccessibleDescription(/„Bearer “/)
      fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Contours' } })
      fireEvent.click(save())
      await waitFor(() => expect(mockPatchUserMapLayer).toHaveBeenCalledWith(1, { name: 'Contours' }))
    })

    it('deletes the key only with the button', async () => {
      await open(KEYED)
      fireEvent.click(screen.getByRole('button', { name: 'Schlüssel löschen' }))
      expect(screen.getByText(/wird der Schlüssel gelöscht und die Karte ausgeschaltet/)).toBeInTheDocument()
      expect(key()).toBeDisabled()
      expect(screen.queryByText(/um den gespeicherten Schlüssel zu behalten/)).not.toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: 'Schlüssel behalten' }))
      expect(key()).toBeEnabled()
      fireEvent.click(screen.getByRole('button', { name: 'Schlüssel löschen' }))
      fireEvent.click(save())
      await waitFor(() => expect(mockPatchUserMapLayer).toHaveBeenCalledWith(1, { auth_secret: null, enabled: false }))
    })

    it('says when a change also deletes the key', async () => {
      const deletes = () => screen.queryByText(/wird der gespeicherte Schlüssel gelöscht/)
      await open(KEYED)
      expect(deletes()).toBeNull()
      fireEvent.change(header()!, { target: { value: '' } })
      expect(deletes()).toBeInTheDocument()
      fireEvent.change(header()!, { target: { value: 'X-Other' } })
      expect(deletes()).toBeNull()
      fireEvent.change(screen.getByLabelText('Format'), { target: { value: 'vector_style' } })
      expect(header()).toBeNull()
      expect(deletes()).toBeInTheDocument()
    })

    it('explains why an imported map without its key cannot be turned on', async () => {
      mockPatchUserMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'secret_missing' }))
      await open({ ...KEYED, has_secret: false, enabled: false })
      expect(key()).toHaveAccessibleDescription(/Einschalten lässt sie sich erst mit einem Schlüssel/)
      fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
      fireEvent.click(screen.getByRole('checkbox', { name: /Layer A/ }))
      expect(await screen.findByText(/Ohne ihn kann die Karte nicht eingeschaltet sein/)).toBeInTheDocument()
      expect(screen.queryByText(/API error/)).toBeNull()
    })

    it('asks before the browser loads a map with a key', async () => {
      await open(KEYED)
      fireEvent.click(choice())
      const dialog = screen.getByText('Schlüssel verwerfen?').closest('[role="dialog"]') as HTMLElement
      fireEvent.click(within(dialog).getByRole('button', { name: 'Abbrechen' }))
      expect(choice()).toBeChecked()

      fireEvent.click(choice())
      fireEvent.click(screen.getByRole('button', { name: 'Verwerfen' }))
      expect(choice()).not.toBeChecked()
      expect(key()).toBeNull()
      fireEvent.click(save())
      await waitFor(() =>
        expect(mockPatchUserMapLayer).toHaveBeenCalledWith(1, { proxy_through_backend: false, auth_header: null }),
      )
    })

    it('explains that another server needs the key again', async () => {
      mockPatchUserMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'secret_required_for_new_host' }))
      await open(KEYED)
      fireEvent.change(screen.getByLabelText(/URL/), {
        target: { value: 'https://other.example.org/{z}/{x}/{y}.png' },
      })
      expect(key()).toHaveAccessibleDescription(/gilt nur für den bisherigen Server/)
      expect(key()).not.toHaveAccessibleDescription(/um den gespeicherten Schlüssel zu behalten/)
      fireEvent.click(save())
      await waitFor(() => expect(screen.getAllByText(/gilt nur für den bisherigen Server/)).toHaveLength(2))
    })

    it('warns about a server without encryption', async () => {
      await open(KEYED)
      expect(key()).not.toHaveAccessibleDescription(/mitlesen/)
      fireEvent.change(screen.getByLabelText(/URL/), { target: { value: 'http://nas.example.org/{z}/{x}/{y}.png' } })
      expect(key()).toHaveAccessibleDescription(/mitlesen/)
    })

    it('keeps the field for the header while it is emptied', async () => {
      await open(KEYED)
      fireEvent.change(screen.getByLabelText(/URL/), {
        target: { value: 'https://tiles.example.org/{z}/{x}/{y}.png?key={secret}' },
      })
      expect(header()).toHaveAccessibleDescription(/nur an einer Stelle/)
      fireEvent.focus(header()!)
      fireEvent.change(header()!, { target: { value: '' } })
      expect(header()).toBeInTheDocument()
      fireEvent.blur(header()!)
      expect(header()).toBeNull()
    })
  })

  it('explains an address the API refuses because of its form', async () => {
    mockFetchUserMapLayers.mockResolvedValue([])
    mockCreateUserMapLayer.mockRejectedValue(
      new ApiError(422, '', { error: 'unsupported_projection', message: 'url_template: CRS must be EPSG:3857' }),
    )

    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => screen.getByRole('button', { name: /Layer hinzufügen/ }))

    fireEvent.click(screen.getByRole('button', { name: /Layer hinzufügen/ }))
    await waitFor(() => screen.getByText('Layer hinzufügen', { selector: 'h2' }))

    fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Plain' } })
    fireEvent.change(screen.getByLabelText(/URL/), {
      target: { value: 'https://tiles.example.org/{z}/{x}/{y}.png' },
    })
    const saveBtn = screen.getAllByRole('button').find(b => b.textContent === 'Speichern')!
    fireEvent.click(saveBtn)

    await waitFor(() => {
      expect(screen.getByText(/muss die Projektion EPSG:3857 verwenden/)).toBeInTheDocument()
    })
  })

  it('explains an unusable address while it is entered and does not send it', async () => {
    mockFetchUserMapLayers.mockResolvedValue([])
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Layer hinzufügen/ }))
    await screen.findByText('Layer hinzufügen', { selector: 'h2' })
    fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Plain' } })
    const address = screen.getByLabelText(/URL/)
    const save = screen.getByRole('button', { name: 'Speichern' })

    fireEvent.change(address, { target: { value: 'http://tiles.example.org/{z}/{x}/{y}.png' } })
    fireEvent.blur(address)
    expect(address).toHaveAccessibleDescription(/Schalte „Über Skadia laden“ ein/)
    expect(address).toBeInvalid()
    expect(save).toBeDisabled()

    fireEvent.change(address, { target: { value: 'https://tiles.example.org/{z}/{x}/{-y}.png' } })
    expect(address).toHaveAccessibleDescription('')
    expect(save).toBeEnabled()
  })

  it('clears an emptied attribution and zoom limit', async () => {
    mockFetchUserMapLayers.mockResolvedValue([
      { ...makeLayer(1, 'Mine'), attribution: 'Example', min_zoom: 3, max_zoom: 12 },
    ])
    mockPatchUserMapLayer.mockResolvedValue(undefined)
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Bearbeiten/ }))
    fireEvent.change(await screen.findByLabelText('Attribution'), { target: { value: '' } })
    fireEvent.input(screen.getByLabelText('Max. Zoom'), { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mockPatchUserMapLayer).toHaveBeenCalledOnce())
    expect(mockPatchUserMapLayer.mock.calls[0][1]).toEqual({ attribution: null, max_zoom: null })
  })

  it('does not save zoom limits that no layer can have', async () => {
    mockFetchUserMapLayers.mockResolvedValue([{ ...makeLayer(1, 'Mine'), min_zoom: 13, max_zoom: 12 }])
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Bearbeiten/ }))
    const save = screen.getByRole('button', { name: 'Speichern' })
    const min = screen.getByLabelText('Min. Zoom')
    // Limits stored that way do not keep the rest of the layer from being edited.
    expect(save).toBeEnabled()
    fireEvent.input(min, { target: { value: '14' } })
    expect(min).toHaveAttribute('aria-invalid', 'true')
    expect(min).toHaveAccessibleDescription(/ganze Zahlen von 0 bis 24/)
    expect(save).toBeDisabled()
    fireEvent.input(min, { target: { value: '3' } })
    expect(min).toHaveAttribute('aria-invalid', 'false')
    expect(save).toBeEnabled()

    // The browser reports an unfinished "-" as empty, like the emptied field
    // before and after it.
    const unfinished = (badInput: boolean) =>
      Object.defineProperty(min, 'validity', { value: { badInput }, configurable: true })
    fireEvent.input(min, { target: { value: '' } })
    expect(save).toBeEnabled()
    unfinished(true)
    fireEvent.input(min)
    expect(save).toBeDisabled()
    unfinished(false)
    fireEvent.input(min)
    expect(save).toBeEnabled()
  })

  it.each([
    ['name_too_long', 'Der Name ist zu lang (höchstens 200 Zeichen)'],
    ['attribution_too_long', 'Die Attribution ist zu lang (höchstens 500 Zeichen)'],
  ])('explains %s', async (error, text) => {
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(1, 'Mine')])
    mockPatchUserMapLayer.mockRejectedValue(new ApiError(422, '', { error }))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Bearbeiten/ }))
    fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'Renamed' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it.each([
    ['too many requests', new ApiError(429, 'raw answer', { error: 'rate limit exceeded' }), /^Zu viele Anfragen/],
    ['an unknown code', new ApiError(409, 'raw answer', { error: 'other' }), /konnte nicht gespeichert werden/],
    ['a lost connection', new Error('raw answer'), /konnte nicht gespeichert werden/],
  ])('explains %s without the raw answer, in the form and in the list', async (_name, error, text) => {
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(1, 'Mine')])
    mockPatchUserMapLayer.mockRejectedValue(error)
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('checkbox'))
    expect(await screen.findByText(text)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Bearbeiten' }))
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Renamed' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(screen.getAllByText(text)).toHaveLength(2))
    expect(screen.queryByText(/raw answer/)).not.toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('Renamed')
  })

  it('closes the form when there is no room for another layer', async () => {
    mockCreateUserMapLayer.mockRejectedValue(new ApiError(422, '', { error: 'limit_reached', limit: 2 }))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Layer hinzufügen/ }))
    fireEvent.change(screen.getByLabelText('Aus Vorlage (optional)'), { target: { value: 'bavariaAerial' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(/^Limit erreicht/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Speichern' })).not.toBeInTheDocument()
    // Another tab may have added the last one.
    await waitFor(() => expect(mockFetchUserMapLayers).toHaveBeenCalledTimes(2))
  })

  it('saves tile size and area and explains an area that cannot be saved', async () => {
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(1, 'Mine')])
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Bearbeiten/ }))
    const save = screen.getByRole('button', { name: 'Speichern' })
    const enter = (label: RegExp, value: string) => fireEvent.input(screen.getByLabelText(label), { target: { value } })
    fireEvent.change(screen.getByLabelText(/Kachelgröße/), { target: { value: '512' } })
    enter(/West/, '12')
    expect(screen.getByText(/alle vier Felder/)).toBeInTheDocument()
    expect(save).toBeDisabled()
    enter(/Süd/, '47')
    enter(/Ost/, '10')
    enter(/Nord/, '48')
    expect(screen.getByText(/Das Gebiet ist ungültig/)).toBeInTheDocument()
    expect(save).toBeDisabled()
    enter(/West/, '-10')
    fireEvent.click(save)
    await waitFor(() => expect(mockPatchUserMapLayer).toHaveBeenCalledOnce())
    expect(mockPatchUserMapLayer.mock.calls[0][1]).toEqual({
      tile_size: 512,
      bounds_west: -10,
      bounds_south: 47,
      bounds_east: 10,
      bounds_north: 48,
    })
  })

  it.each([
    ['changed', 412, /inzwischen geändert/],
    ['deleted', 404, /inzwischen gelöscht/],
  ])('closes the form and reloads when the layer was %s meanwhile', async (_name, status, text) => {
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(1, 'Mine')])
    mockPatchUserMapLayer.mockRejectedValue(new ApiError(status, '', {}))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Bearbeiten/ }))
    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: 'Renamed' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Speichern' })).not.toBeInTheDocument()
    await waitFor(() => expect(mockFetchUserMapLayers).toHaveBeenCalledTimes(2))
  })

  it('says so when a layer that is switched off was deleted meanwhile', async () => {
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(1, 'Mine')])
    mockPatchUserMapLayer.mockRejectedValue(new ApiError(404, '', {}))
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('checkbox'))
    expect(await screen.findByText(/inzwischen gelöscht/)).toBeInTheDocument()
  })

  it('keeps a stored address of the older form editable', async () => {
    mockFetchUserMapLayers.mockResolvedValue([
      { ...makeLayer(1, 'Older layer'), url_template: 'https://{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png' },
    ])
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: /Bearbeiten/ }))
    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: 'Renamed' } })
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
  })

  it('marks a stored layer with a plain http address', async () => {
    mockFetchUserMapLayers.mockResolvedValue([
      { ...makeLayer(1, 'Older layer'), url_template: 'http://tiles.example.org/{z}/{x}/{y}.png' },
      makeLayer(2, 'Current layer'),
    ])

    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    await waitFor(() => screen.getByText('Older layer'))

    const badges = screen.getAllByText('Braucht https-Adresse')
    expect(badges).toHaveLength(1)
    expect(badges[0].closest('li')?.textContent).toContain('Older layer')
    expect(badges[0]).toHaveAttribute('title', expect.stringContaining('https://'))
    // Screen readers get the explanation with the badge, not only as a tooltip.
    expect(badges[0].querySelector('.sr-only')).toHaveTextContent('Ändere die Adresse auf https://')
  })

  it.each([false, true])(
    'keeps stored vector attribution and zoom values when changing the name (temporary source change: %s)',
    async switchSource => {
      mockFetchUserMapLayers.mockResolvedValue([
        {
          ...makeLayer(1, 'Vector map'),
          source_kind: 'vector_style',
          url_template: undefined,
          style_url: 'https://maps.example.org/style.json',
          attribution: 'Stored credit',
          min_zoom: 18,
          max_zoom: 3,
        },
      ])
      render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
      fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
      expect(screen.getByLabelText('Style-URL')).toBeRequired()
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
      fireEvent.change(screen.getByLabelText('Style-URL'), { target: { value: 'https://maps.example.org/style.json' } })
      fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Renamed' } })
      expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
      fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
      await waitFor(() => expect(mockPatchUserMapLayer).toHaveBeenCalledWith(1, { name: 'Renamed' }))
    },
  )

  it('still offers attribution and zoom controls for raster layers', async () => {
    mockFetchUserMapLayers.mockResolvedValue([makeLayer(1, 'Raster map')])
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    expect(screen.getByLabelText('Attribution')).toBeInTheDocument()
    expect(screen.getByLabelText('Min. Zoom')).toBeInTheDocument()
    expect(screen.getByLabelText('Max. Zoom')).toBeInTheDocument()
  })

  it('does not send edited raster metadata when creating an external vector style', async () => {
    render(<UserCustomLayersSection />, { wrapper: makeWrapper() })
    fireEvent.click(await screen.findByRole('button', { name: 'Layer hinzufügen' }))
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Vector map' } })
    fireEvent.input(screen.getByLabelText('Min. Zoom'), { target: { value: '18' } })
    fireEvent.input(screen.getByLabelText('Max. Zoom'), { target: { value: '3' } })
    fireEvent.change(screen.getByLabelText('Attribution'), { target: { value: 'x'.repeat(501) } })
    const source = screen
      .getAllByRole('combobox')
      .find(element => element.querySelector('option[value="vector_style"]'))!
    fireEvent.change(source, { target: { value: 'vector_style' } })
    fireEvent.change(screen.getByLabelText('Style-URL'), {
      target: { value: 'https://maps.example.org/style.json' },
    })
    const save = screen.getByRole('button', { name: 'Speichern' })
    expect(save).toBeEnabled()
    fireEvent.click(save)
    await waitFor(() => expect(mockCreateUserMapLayer).toHaveBeenCalledTimes(1))
    expect(mockCreateUserMapLayer.mock.calls[0][0]).toEqual(
      expect.objectContaining({
        source_kind: 'vector_style',
        attribution: null,
        min_zoom: null,
        max_zoom: null,
      }),
    )
  })
})
