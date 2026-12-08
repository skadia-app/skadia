import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ExpertActionsPanel } from './ExpertActionsPanel'
import { capabilitiesWith } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  caps: null as unknown,
  buildSegments: vi.fn(),
  retryEnrichment: vi.fn(),
  importLifts: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  buildRoutingSegmentsLocally: mocks.buildSegments,
  retryMapEnrichment: mocks.retryEnrichment,
}))

vi.mock('@/api/osm', () => ({ importLifts: mocks.importLifts }))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.caps, isLoading: false }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

const ALL_CAPS = ['brouter_segment_build', 'routing_tiles', 'osm_enrichment', 'segment_osm_lift_import', 'osm_import']

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

describe('ExpertActionsPanel', () => {
  beforeEach(() => {
    mocks.caps = capabilitiesWith(ALL_CAPS)
    mocks.buildSegments.mockReset()
    mocks.buildSegments.mockResolvedValue({ job_id: 'j1', status: 'started' })
    mocks.retryEnrichment.mockReset()
    mocks.retryEnrichment.mockResolvedValue({ job_id: 'j2', status: 'started' })
    mocks.addToast.mockReset()
  })

  it('keeps the enrichment retry and offers no landmark rebuild', async () => {
    render(<ExpertActionsPanel hasOsmData segmentBuildModeOffered={false} />, { wrapper })
    expect(screen.queryByRole('button', { name: 'Landmarken neu berechnen' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Anreichern wiederholen' }))
    await waitFor(() => expect(mocks.retryEnrichment).toHaveBeenCalled())
    expect(screen.getByRole('button', { name: 'Lift-Segmente importieren' })).toBeEnabled()
  })

  it('offers the local segment build while the server has no build mode', async () => {
    render(<ExpertActionsPanel hasOsmData segmentBuildModeOffered={false} />, { wrapper })
    await userEvent.click(screen.getByRole('button', { name: 'BRouter-Segmente lokal bauen' }))
    await waitFor(() => expect(mocks.buildSegments).toHaveBeenCalled())
  })

  it('hides the local segment build once the server offers the build mode', () => {
    render(<ExpertActionsPanel hasOsmData segmentBuildModeOffered />, { wrapper })
    expect(screen.queryByRole('button', { name: 'BRouter-Segmente lokal bauen' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Anreichern wiederholen' })).toBeInTheDocument()
  })

  it('needs map data for the enrichment retry', () => {
    render(<ExpertActionsPanel hasOsmData={false} segmentBuildModeOffered />, { wrapper })
    expect(screen.getByRole('button', { name: 'Anreichern wiederholen' })).toBeDisabled()
  })
})
