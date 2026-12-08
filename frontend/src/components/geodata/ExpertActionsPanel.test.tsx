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
  retryEnrichment: vi.fn(),
  importLifts: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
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
    mocks.retryEnrichment.mockReset()
    mocks.retryEnrichment.mockResolvedValue({ job_id: 'j2', status: 'started' })
    mocks.addToast.mockReset()
  })

  it('keeps the enrichment retry and offers no landmark rebuild or local segment build', async () => {
    render(<ExpertActionsPanel hasOsmData />, { wrapper })
    expect(screen.queryByRole('button', { name: 'Landmarken neu berechnen' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'BRouter-Segmente lokal bauen' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Anreichern wiederholen' }))
    await waitFor(() => expect(mocks.retryEnrichment).toHaveBeenCalled())
    expect(screen.getByRole('button', { name: 'Lift-Segmente importieren' })).toBeEnabled()
  })

  it('needs map data for the enrichment retry', () => {
    render(<ExpertActionsPanel hasOsmData={false} />, { wrapper })
    expect(screen.getByRole('button', { name: 'Anreichern wiederholen' })).toBeDisabled()
  })
})
