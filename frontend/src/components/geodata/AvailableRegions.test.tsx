import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { AvailableGeoArea } from '@/api/geodata'
import { i18n } from '@/i18n/i18n'
import AvailableRegions, { GEODATA_ADMIN_PATH, GeodataAdminHint } from './AvailableRegions'
import { capabilitiesWith } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  caps: null as unknown,
  isAdmin: false,
  fetchAreas: vi.fn(),
  fetchRequests: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  fetchAvailableGeoAreas: mocks.fetchAreas,
  fetchGeoAreaRequests: mocks.fetchRequests,
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.caps, isLoading: false }),
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

// The request dialog (with its map) is tested on its own.
vi.mock('./AreaRequestDialog', () => ({ default: () => null }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ isAdmin: mocks.isAdmin }),
}))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return (
    <MemoryRouter>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </MemoryRouter>
  )
}

function area(overrides: Partial<AvailableGeoArea>): AvailableGeoArea {
  return {
    label: 'Region A',
    kind: 'catalog',
    features: ['osm_data', 'elevation', 'routing_brouter'],
    source_timestamp: '2026-04-21T00:00:00Z',
    cells: { min_lon: 9, min_lat: 46, max_lon: 18, max_lat: 50 },
    ...overrides,
  }
}

function cellsOf(label: string): string[] {
  const row = screen.getByRole('rowheader', { name: label }).closest('tr') as HTMLElement
  return within(row)
    .getAllByRole('cell')
    .map(c => c.textContent ?? '')
}

describe('AvailableRegions', () => {
  beforeEach(() => {
    mocks.caps = capabilitiesWith(['osm_import', 'brouter_segment_download'])
    mocks.isAdmin = false
    mocks.fetchAreas.mockReset()
    mocks.fetchRequests.mockReset()
    mocks.fetchRequests.mockResolvedValue({ enabled: false, max_pending: 5, requests: [] })
  })

  it('lists each area with analysis, route planning, offline map and the date of its map data', async () => {
    mocks.fetchAreas.mockResolvedValue([
      area({ label: 'Region B', features: ['osm_data'], source_timestamp: '2026-12-07T10:00:00Z' }),
      area({ label: 'Region A', features: ['osm_data', 'elevation', 'routing_brouter', 'offline_map'] }),
      area({ label: 'Region C', features: ['routing_badrouter'], source_timestamp: null }),
    ])
    render(<AvailableRegions />, { wrapper })

    expect(await screen.findByRole('rowheader', { name: 'Region A' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Verfügbare Gebiete auf diesem Server' })).toBeInTheDocument()
    expect(screen.getAllByRole('rowheader').map(h => h.textContent)).toEqual(['Region A', 'Region B', 'Region C'])
    expect(cellsOf('Region A')).toEqual(['verfügbar', 'verfügbar', 'verfügbar', '21.04.2026'])
    expect(cellsOf('Region B')).toEqual(['verfügbar', 'nicht verfügbar', 'nicht verfügbar', '07.12.2026'])
    expect(cellsOf('Region C')[0]).toBe('nicht verfügbar')
    expect(cellsOf('Region C')[1]).toBe('verfügbar')
    expect(cellsOf('Region C')[2]).toBe('nicht verfügbar')
    for (const name of ['Gebiet', 'Auswertung', 'Routenplanung', 'Offline-Karte', 'Stand']) {
      expect(screen.getByRole('columnheader', { name })).toBeInTheDocument()
    }
  })

  it('names catalogue areas in the UI language unless an admin renamed them, rectangles by their label', async () => {
    mocks.fetchAreas.mockResolvedValue([
      area({ label: 'Österreich', region_id: 'austria', label_default: true, iso: ['AT'] }),
      area({ label: 'Mein Tirol', region_id: 'austria', label_default: false, iso: ['AT'] }),
      area({ label: 'Alpen', region_id: 'alps' }),
      area({ label: 'Gardasee', kind: 'bbox' }),
    ])
    await i18n.changeLanguage('fr')
    try {
      render(<AvailableRegions />, { wrapper })
      expect(await screen.findByRole('rowheader', { name: 'Autriche' })).toBeInTheDocument()
      expect(screen.getAllByRole('rowheader').map(h => h.textContent)).toEqual([
        'Alpes',
        'Autriche',
        'Gardasee',
        'Mein Tirol',
      ])
    } finally {
      await i18n.changeLanguage('de')
    }
  })

  it('adds the entry "Gebiet anfragen" below the areas while the server accepts requests', async () => {
    mocks.fetchAreas.mockResolvedValue([area({})])
    mocks.fetchRequests.mockResolvedValue({ enabled: true, max_pending: 5, requests: [] })
    render(<AvailableRegions />, { wrapper })
    expect(await screen.findByRole('button', { name: 'Gebiet anfragen' })).toBeInTheDocument()
    expect(screen.getByRole('rowheader', { name: 'Region A' })).toBeInTheDocument()
  })

  it('says when no area is set up', async () => {
    mocks.fetchAreas.mockResolvedValue([])
    render(<AvailableRegions />, { wrapper })
    expect(await screen.findByText('Auf diesem Server sind noch keine Gebiete eingerichtet.')).toBeInTheDocument()
  })

  it('says when the areas cannot be loaded', async () => {
    mocks.fetchAreas.mockRejectedValue(new Error('HTTP 500'))
    render(<AvailableRegions />, { wrapper })
    expect(await screen.findByText('Die Gebiete konnten nicht geladen werden.')).toBeInTheDocument()
  })

  it('stays hidden and asks nothing when the server offers no geodata', () => {
    mocks.caps = capabilitiesWith([])
    render(<AvailableRegions />, { wrapper })
    expect(screen.queryByRole('heading')).not.toBeInTheDocument()
    expect(mocks.fetchAreas).not.toHaveBeenCalled()
  })
})

describe('GeodataAdminHint', () => {
  beforeEach(() => {
    mocks.caps = capabilitiesWith(['osm_import'])
  })

  it('links admins to the Daten tab', () => {
    mocks.isAdmin = true
    render(<GeodataAdminHint />, { wrapper })
    expect(screen.getByText(/Gebiete und Geodaten dieses Servers verwaltest du unter/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Admin › Geodaten' })).toHaveAttribute('href', GEODATA_ADMIN_PATH)
    expect(GEODATA_ADMIN_PATH).toContain('section=data')
  })

  it('is not shown to other users', () => {
    mocks.isAdmin = false
    render(<GeodataAdminHint />, { wrapper })
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })
})
