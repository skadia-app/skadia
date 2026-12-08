import '@testing-library/jest-dom/vitest'
import { render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { capabilitiesWith } from '@/components/geodata/geodataTestData'
import AdminMapLayersSubTab from './AdminMapLayersSubTab'

const mocks = vi.hoisted(() => ({ caps: null as unknown }))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.caps, isLoading: false }),
}))

vi.mock('@/components/admin/MapLayersAdminSection', () => ({
  MapLayersAdminSection: () => <div>MapLayersAdminSection</div>,
}))

vi.mock('@/components/admin/SystemLayerVisibilityAdminSection', () => ({
  SystemLayerVisibilityAdminSection: () => <div>SystemLayerVisibilityAdminSection</div>,
}))

vi.mock('@/components/OfflineMapSettings', () => ({
  OfflineMapSettings: () => <div>OfflineMapSettings</div>,
}))

const catalogUrl = `${window.location.origin}/api/v1/tiles/catalog`

describe('AdminMapLayersSubTab', () => {
  beforeEach(() => {
    // A catalog probe that never answers unless a test says otherwise.
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise<Response>(() => {})),
    )
    mocks.caps = capabilitiesWith(['system_layers_vector', 'offline_map'])
  })

  it('holds the map layers, their visibility and the tile server with the offline map', async () => {
    vi.mocked(fetch).mockResolvedValue(
      new Response(JSON.stringify({ tiles: { waters: {}, heatmap_lines: {} } }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )

    render(<AdminMapLayersSubTab />)

    expect(screen.getByText('MapLayersAdminSection')).toBeInTheDocument()
    expect(screen.getByText('SystemLayerVisibilityAdminSection')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Kachel-Server und Offline-Karte' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Vektorkachel-Server' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Offline-Basemap (PMTiles)' })).toBeInTheDocument()
    expect(screen.getByText('OfflineMapSettings')).toBeInTheDocument()

    expect(await screen.findByText('Verbunden')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledWith(catalogUrl, expect.objectContaining({ cache: 'no-store' }))
    expect(screen.getByText(catalogUrl)).toBeInTheDocument()
    const sourcesBlock = screen.getByText('Tile-Quellen (2)').parentElement as HTMLElement
    const sources = within(sourcesBlock)
      .getAllByRole('listitem')
      .map(li => li.textContent)
    expect(sources).toEqual(['heatmap_lines', 'waters'])
  })

  it('leaves the geodata controls to the Daten tab', () => {
    render(<AdminMapLayersSubTab />)
    for (const gone of [
      /Import-Assistent/,
      /Alle Regionen aktualisieren/,
      /Lift-Segmente importieren/,
      /Automatische Updates/,
      /OSM-Geodaten/,
      /Routing-Dienste/,
    ]) {
      expect(screen.queryByText(gone)).not.toBeInTheDocument()
    }
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
  })

  it('reports the tile server as unavailable when the catalog request fails', async () => {
    mocks.caps = capabilitiesWith(['system_layers_vector'])
    vi.mocked(fetch).mockResolvedValue(new Response('Not Found', { status: 404 }))

    render(<AdminMapLayersSubTab />)

    expect(await screen.findByRole('button', { name: 'Erneut versuchen' })).toBeInTheDocument()
    expect(screen.getByText('Nicht verfügbar')).toBeInTheDocument()
    expect(screen.queryByText(/Tile-Quellen/)).not.toBeInTheDocument()
    expect(
      screen.getByText('Offline-Karten sind konfiguriert, aber die PMTiles-Artefakte sind aktuell nicht verfügbar.'),
    ).toBeInTheDocument()
  })

  it('shows no tile server section and probes nothing without tile features', () => {
    mocks.caps = capabilitiesWith([])
    render(<AdminMapLayersSubTab />)
    expect(screen.getByText('MapLayersAdminSection')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Kachel-Server und Offline-Karte' })).not.toBeInTheDocument()
    expect(fetch).not.toHaveBeenCalled()
  })
})
