import '@testing-library/jest-dom/vitest'
import { render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { capabilitiesWith } from './geodataTestData'
import { TileServerPanel } from './TileServerPanel'

const mocks = vi.hoisted(() => ({ caps: null as unknown }))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.caps, isLoading: false }),
}))

const catalogUrl = `${window.location.origin}/api/v1/tiles/catalog`

describe('TileServerPanel', () => {
  beforeEach(() => {
    // A catalog probe that never answers unless a test says otherwise.
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise<Response>(() => {})),
    )
    mocks.caps = capabilitiesWith(['system_layers_vector', 'offline_map'])
  })

  it('shows the status of the tile server and its published sources', async () => {
    vi.mocked(fetch).mockResolvedValue(
      new Response(JSON.stringify({ tiles: { waters: {}, heatmap_lines: {} } }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    render(<TileServerPanel />)

    expect(screen.getByRole('heading', { name: 'Vektorkachel-Server' })).toBeInTheDocument()
    expect(await screen.findByText('Verbunden')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledWith(catalogUrl, expect.objectContaining({ cache: 'no-store' }))
    expect(screen.getByText(catalogUrl)).toBeInTheDocument()
    const sourcesBlock = screen.getByText('Tile-Quellen (2)').parentElement as HTMLElement
    const sources = within(sourcesBlock)
      .getAllByRole('listitem')
      .map(li => li.textContent)
    expect(sources).toEqual(['heatmap_lines', 'waters'])
  })

  it('reports the tile server as unavailable when the catalog request fails', async () => {
    mocks.caps = capabilitiesWith(['system_layers_vector'])
    vi.mocked(fetch).mockResolvedValue(new Response('Not Found', { status: 404 }))
    render(<TileServerPanel />)

    expect(await screen.findByRole('button', { name: 'Erneut versuchen' })).toBeInTheDocument()
    expect(screen.getByText('Nicht verfügbar')).toBeInTheDocument()
    expect(screen.queryByText(/Tile-Quellen/)).not.toBeInTheDocument()
  })

  it('shows nothing and probes nothing without tile features', () => {
    mocks.caps = capabilitiesWith([])
    const { container } = render(<TileServerPanel />)
    expect(container).toBeEmptyDOMElement()
    expect(fetch).not.toHaveBeenCalled()
  })
})
