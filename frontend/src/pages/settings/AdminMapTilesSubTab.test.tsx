import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AdminMapTilesSubTab from './AdminMapTilesSubTab'
import { ToastProvider } from '@/lib/toast'

const useCapabilities = vi.fn()
const fetchOSMStatus = vi.fn()
const fetchOSMRegionStatus = vi.fn()
const getOSMSchedule = vi.fn()
const osmRegionManager = vi.fn()

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => useCapabilities(),
}))

vi.mock('@/api/osm', () => ({
  fetchOSMStatus: () => fetchOSMStatus(),
  importLifts: vi.fn(),
  fetchOSMRegionStatus: () => fetchOSMRegionStatus(),
  getOSMSchedule: () => getOSMSchedule(),
  setOSMSchedule: vi.fn(),
}))

vi.mock('@/components/admin/MapLayersAdminSection', () => ({
  MapLayersAdminSection: () => <div>MapLayersAdminSection</div>,
}))

vi.mock('@/components/admin/SystemLayerVisibilityAdminSection', () => ({
  SystemLayerVisibilityAdminSection: () => <div>SystemLayerVisibilityAdminSection</div>,
}))

vi.mock('@/components/DEMSettings', () => ({
  DEMSettings: () => <div>DEMSettings</div>,
}))

vi.mock('@/components/OfflineMapSettings', () => ({
  OfflineMapSettings: () => <div>OfflineMapSettings</div>,
}))

vi.mock('@/components/OSMRegionManager', () => ({
  OSMRegionManager: (props: { fullGeodataAvailable?: boolean }) => {
    osmRegionManager(props)
    return <div>OSMRegionManager {String(props.fullGeodataAvailable)}</div>
  },
}))

vi.mock('@/components/OSMImportModal', () => ({
  default: () => <div>OSMImportModal</div>,
}))

function wrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <ToastProvider>
        <QueryClientProvider client={qc}>{children}</QueryClientProvider>
      </ToastProvider>
    )
  }
}

describe('AdminMapTilesSubTab capability gates', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.stubGlobal('fetch', vi.fn())
    useCapabilities.mockReturnValue({
      isLoading: false,
      data: {
        features: {
          osm_import: { configured: false, available: false, reason: 'core_profile' },
          dem_correction: { configured: false, available: false, reason: 'core_profile' },
          offline_map: { configured: false, available: false, reason: 'core_profile' },
          routing_tiles: { configured: false, available: false, reason: 'core_profile' },
          system_layers_vector: { configured: false, available: false, reason: 'core_profile' },
          brouter: { configured: true, available: true },
          brouter_segment_download: { configured: true, available: true },
        },
      },
    })
  })

  it('does not start Full-only admin queries in Core', async () => {
    render(<AdminMapTilesSubTab />, { wrapper: wrapper() })

    expect(await screen.findByText('BRouter-Segmente')).toBeInTheDocument()
    expect(screen.queryByText('DEMSettings')).not.toBeInTheDocument()
    expect(screen.queryByText('OfflineMapSettings')).not.toBeInTheDocument()

    await waitFor(() =>
      expect(osmRegionManager).toHaveBeenCalledWith(expect.objectContaining({ fullGeodataAvailable: false })),
    )
    expect(fetchOSMStatus).not.toHaveBeenCalled()
    expect(fetchOSMRegionStatus).not.toHaveBeenCalled()
    expect(getOSMSchedule).not.toHaveBeenCalled()
  })

  it('keeps configured bootstrap operations visible when runtime artifacts are unavailable', async () => {
    useCapabilities.mockReturnValue({
      isLoading: false,
      data: {
        features: {
          osm_import: { configured: true, available: false, reason: 'missing_artifacts' },
          dem_correction: { configured: true, available: false, reason: 'missing_artifacts' },
          offline_map: { configured: true, available: false, reason: 'missing_artifacts' },
          routing_tiles: { configured: true, available: false, reason: 'missing_artifacts' },
          system_layers_vector: { configured: true, available: false, reason: 'missing_artifacts' },
          segment_osm_lift_import: { configured: true, available: false, reason: 'missing_artifacts' },
        },
      },
    })

    render(<AdminMapTilesSubTab />, { wrapper: wrapper() })

    expect(await screen.findByText('OSM-Geodaten')).toBeInTheDocument()
    expect(screen.getAllByText('Nicht verfügbar').length).toBeGreaterThan(0)
    expect(screen.getByText('DEMSettings')).toBeInTheDocument()
    expect(screen.queryByText('OfflineMapSettings')).not.toBeInTheDocument()
    expect(screen.queryByText('Erneut prüfen')).not.toBeInTheDocument()
    expect(fetch).not.toHaveBeenCalled()
    expect(screen.getByText('Import-Assistent')).toBeInTheDocument()
    expect(screen.queryByText('Lift-Segmente importieren')).not.toBeInTheDocument()
  })

  it('probes the tile server catalog and lists its tile sources', async () => {
    useCapabilities.mockReturnValue({
      isLoading: false,
      data: {
        features: {
          osm_import: { configured: false, available: false, reason: 'core_profile' },
          dem_correction: { configured: false, available: false, reason: 'core_profile' },
          offline_map: { configured: false, available: false, reason: 'core_profile' },
          routing_tiles: { configured: false, available: false, reason: 'core_profile' },
          system_layers_vector: { configured: true, available: true },
        },
      },
    })
    vi.mocked(fetch).mockResolvedValue(
      new Response(
        JSON.stringify({
          tiles: {
            waters: { content_type: 'application/x-protobuf' },
            heatmap_lines: { content_type: 'application/x-protobuf' },
          },
          sprites: {},
          fonts: {},
          styles: {},
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    )

    render(<AdminMapTilesSubTab />, { wrapper: wrapper() })

    expect(await screen.findByText('Verbunden')).toBeInTheDocument()
    const expectedCatalogUrl = `${window.location.origin}/api/v1/tiles/catalog`
    expect(fetch).toHaveBeenCalledWith(expectedCatalogUrl, expect.objectContaining({ cache: 'no-store' }))
    expect(screen.getByText(expectedCatalogUrl)).toBeInTheDocument()
    const sourcesBlock = screen.getByText('Tile-Quellen (2)').parentElement as HTMLElement
    const sources = within(sourcesBlock)
      .getAllByRole('listitem')
      .map(li => li.textContent)
    expect(sources).toEqual(['heatmap_lines', 'waters'])
  })

  it('reports the tile server as unavailable when the catalog request fails', async () => {
    useCapabilities.mockReturnValue({
      isLoading: false,
      data: {
        features: {
          osm_import: { configured: false, available: false, reason: 'core_profile' },
          dem_correction: { configured: false, available: false, reason: 'core_profile' },
          offline_map: { configured: false, available: false, reason: 'core_profile' },
          routing_tiles: { configured: false, available: false, reason: 'core_profile' },
          system_layers_vector: { configured: true, available: true },
        },
      },
    })
    vi.mocked(fetch).mockResolvedValue(new Response('Not Found', { status: 404 }))

    render(<AdminMapTilesSubTab />, { wrapper: wrapper() })

    expect(await screen.findByRole('button', { name: 'Erneut versuchen' })).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledWith(`${window.location.origin}/api/v1/tiles/catalog`, expect.anything())
    expect(screen.getAllByText('Nicht verfügbar').length).toBeGreaterThan(0)
    expect(screen.queryByText(/Tile-Quellen/)).not.toBeInTheDocument()
  })

  it('uses a generic label for unknown OSM status categories', async () => {
    useCapabilities.mockReturnValue({
      isLoading: false,
      data: {
        features: {
          osm_import: { configured: true, available: true },
          dem_correction: { configured: false, available: false, reason: 'core_profile' },
          offline_map: { configured: false, available: false, reason: 'core_profile' },
          routing_tiles: { configured: false, available: false, reason: 'core_profile' },
          system_layers_vector: { configured: false, available: false, reason: 'core_profile' },
          segment_osm_lift_import: { configured: false, available: false, reason: 'core_profile' },
        },
      },
    })
    fetchOSMStatus.mockResolvedValue({
      has_data: true,
      categories: {
        summit: 2,
        custom_osm_key: 1,
      },
      lifts: 0,
      pistes: 0,
      ways: 0,
      routes: 0,
      railways: 0,
      waterways: 0,
      forests: 0,
      glaciers: 0,
      wetlands: 0,
      boundaries: 0,
      landuse: 0,
    })
    fetchOSMRegionStatus.mockResolvedValue({ regions: [] })

    render(<AdminMapTilesSubTab />, { wrapper: wrapper() })

    expect(await screen.findByText('Gipfel')).toBeInTheDocument()
    expect(screen.getByText('Unbekannte Kategorie')).toBeInTheDocument()
    expect(screen.queryByText('custom osm key')).not.toBeInTheDocument()
    expect(screen.queryByText('custom_osm_key')).not.toBeInTheDocument()
  })

  describe('OSM update schedule', () => {
    function renderWithRegion(schedule: Record<string, unknown>) {
      useCapabilities.mockReturnValue({
        isLoading: false,
        data: {
          features: {
            osm_import: { configured: true, available: true },
            dem_correction: { configured: false, available: false, reason: 'core_profile' },
            offline_map: { configured: false, available: false, reason: 'core_profile' },
            routing_tiles: { configured: false, available: false, reason: 'core_profile' },
            system_layers_vector: { configured: false, available: false, reason: 'core_profile' },
            segment_osm_lift_import: { configured: false, available: false, reason: 'core_profile' },
          },
        },
      })
      fetchOSMStatus.mockResolvedValue({ has_data: false, categories: {} })
      fetchOSMRegionStatus.mockResolvedValue({
        regions: [{ region_id: 'region-a', label: 'Region A', continent: 'europe', status: 'imported' }],
      })
      getOSMSchedule.mockResolvedValue(schedule)
      render(<AdminMapTilesSubTab />, { wrapper: wrapper() })
    }

    it('names a timing set in the scheduled jobs view instead of computing the next update', async () => {
      renderWithRegion({ interval: 'weekly', weekday: 1, day: 1, hour: 3, custom: true })
      expect(await screen.findByText(/wurde unter Admin › Aufgaben festgelegt/)).toBeInTheDocument()
      expect(screen.queryByText(/Nächstes Update/)).not.toBeInTheDocument()
    })

    it('computes the next update for a timing this view can express', async () => {
      renderWithRegion({ interval: 'weekly', weekday: 1, day: 1, hour: 3 })
      expect(await screen.findByText(/Nächstes Update/)).toBeInTheDocument()
      expect(screen.queryByText(/wurde unter Admin › Aufgaben festgelegt/)).not.toBeInTheDocument()
      expect(screen.getByText('Nächste Läufe und Verlauf zeigt Admin › Aufgaben.')).toBeInTheDocument()
      expect(screen.queryByText(/zukünftigen Version/)).not.toBeInTheDocument()
    })
  })
})
