import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { GEODATA_REQUESTS_KEY, type GeoAreaRequest, type GeoAreaRequests } from '@/api/geodata'
import AreaRequestsSection from './AreaRequestsSection'

const mocks = vi.hoisted(() => ({
  fetchRequests: vi.fn(),
  withdraw: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  fetchGeoAreaRequests: mocks.fetchRequests,
  withdrawGeoAreaRequest: mocks.withdraw,
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

// The dialog (with its map) is tested on its own.
vi.mock('./AreaRequestDialog', () => ({
  default: ({ maxPending, maxSqDeg, onClose }: { maxPending: number; maxSqDeg: number; onClose: () => void }) => (
    <div role="dialog" aria-label="request-dialog" data-max={maxPending} data-sqdeg={maxSqDeg}>
      <button type="button" onClick={onClose}>
        close dialog
      </button>
    </div>
  ),
}))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function request(overrides: Partial<GeoAreaRequest> = {}): GeoAreaRequest {
  return {
    id: 'r1',
    kind: 'bbox',
    region_id: null,
    iso: [],
    region_label: '',
    bbox: { min_lon: 6, min_lat: 49.6, max_lon: 6.2, max_lat: 49.8 },
    features: ['osm_data', 'elevation'],
    note: '',
    status: 'pending',
    created_at: '2026-12-01T10:00:00Z',
    decided_at: null,
    decision_note: null,
    area_label: null,
    area_state: null,
    ...overrides,
  }
}

function body(overrides: Partial<GeoAreaRequests> = {}): GeoAreaRequests {
  return { enabled: true, max_pending: 2, max_per_day: 10, max_bbox_sq_deg: 9, requests: [], ...overrides }
}

describe('AreaRequestsSection', () => {
  beforeEach(() => {
    mocks.fetchRequests.mockReset()
    mocks.withdraw.mockReset()
    mocks.withdraw.mockResolvedValue(undefined)
    mocks.addToast.mockReset()
  })

  it('offers "Gebiet anfragen" and the open count while requests are accepted', async () => {
    mocks.fetchRequests.mockResolvedValue(body({ requests: [request()] }))
    render(<AreaRequestsSection />, { wrapper })

    const button = await screen.findByRole('button', { name: 'Gebiet anfragen' })
    expect(button).toBeEnabled()
    expect(screen.getByText('Offene Anfragen: 1 von 2')).toBeInTheDocument()
    await userEvent.click(button)
    const dialog = screen.getByRole('dialog', { name: 'request-dialog' })
    expect(dialog).toHaveAttribute('data-max', '2')
    // The rectangle limit of the server reaches the picker before anything is drawn.
    expect(dialog).toHaveAttribute('data-sqdeg', '9')
  })

  it('shows no entry when requests are off and the user never asked', async () => {
    mocks.fetchRequests.mockResolvedValue(body({ enabled: false }))
    const { container } = render(<AreaRequestsSection />, { wrapper })
    await waitFor(() => expect(mocks.fetchRequests).toHaveBeenCalled())
    expect(container).toBeEmptyDOMElement()
  })

  it('keeps the list but offers no new request while requests are off', async () => {
    mocks.fetchRequests.mockResolvedValue(
      body({ enabled: false, requests: [request({ id: 'r2', status: 'declined', decision_note: 'Too large' })] }),
    )
    render(<AreaRequestsSection />, { wrapper })

    expect(await screen.findByText('Neue Anfragen sind auf diesem Server derzeit ausgeschaltet.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Gebiet anfragen' })).not.toBeInTheDocument()
    expect(screen.getByText('Abgelehnt')).toBeInTheDocument()
    expect(screen.getByText('Hinweis der Admins: Too large')).toBeInTheDocument()
  })

  it('disables the entry and explains the limit when the open requests reach it', async () => {
    mocks.fetchRequests.mockResolvedValue(body({ requests: [request({ id: 'a' }), request({ id: 'b' })] }))
    render(<AreaRequestsSection />, { wrapper })

    expect(await screen.findByRole('button', { name: 'Gebiet anfragen' })).toBeDisabled()
    expect(screen.getByRole('status')).toHaveTextContent('Du hast 2 offene Anfragen.')
  })

  it('lists the own requests with their status, rectangle, note and what became of an approval', async () => {
    mocks.fetchRequests.mockResolvedValue(
      body({
        max_pending: 5,
        requests: [
          request({ id: 'a', note: 'For my tours' }),
          request({
            id: 'b',
            kind: 'catalog',
            region_id: 'luxembourg',
            iso: ['LU'],
            region_label: 'Luxemburg',
            bbox: null,
            features: ['osm_data'],
            status: 'approved',
            decided_at: '2026-12-02T10:00:00Z',
            area_label: 'Luxemburg',
            area_state: 'preparing',
          }),
          request({
            id: 'c',
            status: 'approved',
            decided_at: '2026-12-03T10:00:00Z',
            area_label: 'Mein Gebiet',
            area_state: 'ready',
          }),
          request({
            id: 'd',
            status: 'approved',
            decided_at: '2026-12-04T10:00:00Z',
            area_label: 'Anderes Gebiet',
            area_state: 'failed',
          }),
        ],
      }),
    )
    render(<AreaRequestsSection />, { wrapper })

    expect(await screen.findByText('Offen')).toBeInTheDocument()
    expect(screen.getAllByText('Ausschnitt')).toHaveLength(3)
    expect(screen.getByText('Luxemburg', { selector: 'span' })).toBeInTheDocument()
    expect(screen.getAllByText(/^von 6, 49,6 bis 6,2, 49,8/).length).toBeGreaterThan(0)
    expect(screen.getByText('Deine Notiz: For my tours')).toBeInTheDocument()
    expect(screen.getByText(/Das Gebiet „Luxemburg“ wird eingerichtet\./)).toBeInTheDocument()
    expect(screen.getByText('Das Gebiet „Mein Gebiet“ ist eingerichtet.')).toBeInTheDocument()
    expect(screen.getByText(/Das Gebiet „Anderes Gebiet“ konnte nicht eingerichtet werden\./)).toBeInTheDocument()
    // Only a pending request can be withdrawn.
    expect(screen.getAllByRole('button', { name: /zurückziehen/ })).toHaveLength(1)
  })

  it('withdraws a pending request and reloads the list', async () => {
    mocks.fetchRequests.mockResolvedValue(body({ requests: [request({ id: 'a' })] }))
    render(<AreaRequestsSection />, { wrapper })

    await userEvent.click(await screen.findByRole('button', { name: 'Anfrage für Ausschnitt zurückziehen' }))
    await waitFor(() => expect(mocks.withdraw).toHaveBeenCalledWith('a'))
    await waitFor(() => expect(mocks.fetchRequests).toHaveBeenCalledTimes(2))
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Anfrage zurückgezogen' }))
  })

  it('says so and reloads when the request was decided meanwhile', async () => {
    mocks.fetchRequests.mockResolvedValue(body({ requests: [request({ id: 'a' })] }))
    mocks.withdraw.mockRejectedValue(new ApiError(409, '{}', { error: 'request_not_pending' }))
    render(<AreaRequestsSection />, { wrapper })

    await userEvent.click(await screen.findByRole('button', { name: 'Anfrage für Ausschnitt zurückziehen' }))
    await waitFor(() => expect(mocks.fetchRequests).toHaveBeenCalledTimes(2))
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'error',
        title: 'Die Anfrage konnte nicht zurückgezogen werden.',
        message: 'Die Anfrage wurde inzwischen entschieden oder zurückgezogen.',
      }),
    )
  })

  it('shows nothing when the first load fails: requests may be off and the user may have none', async () => {
    mocks.fetchRequests.mockRejectedValue(new Error('HTTP 500'))
    const { container } = render(<AreaRequestsSection />, { wrapper })
    await waitFor(() => expect(mocks.fetchRequests).toHaveBeenCalled())
    expect(container).toBeEmptyDOMElement()
  })

  it('keeps the list and says so when a reload fails', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    mocks.fetchRequests.mockResolvedValueOnce(body({ requests: [request({ id: 'a' })] }))
    render(
      <QueryClientProvider client={qc}>
        <AreaRequestsSection />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('Offen')).toBeInTheDocument()
    mocks.fetchRequests.mockRejectedValueOnce(new Error('HTTP 500'))
    await act(() => qc.invalidateQueries({ queryKey: GEODATA_REQUESTS_KEY }))
    expect(await screen.findByText('Die Anfragen konnten nicht geladen werden.')).toBeInTheDocument()
    expect(screen.getByText('Offen')).toBeInTheDocument()
  })

  it('reloads the list when a new notification arrives', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    qc.setQueryData(['notifications', 'unread-count'], { unread_count: 1 })
    mocks.fetchRequests.mockResolvedValue(body({ requests: [request({ id: 'a' })] }))
    render(
      <QueryClientProvider client={qc}>
        <AreaRequestsSection />
      </QueryClientProvider>,
    )
    await screen.findByText('Offen')
    expect(mocks.fetchRequests).toHaveBeenCalledTimes(1)
    // A read notification lowers the count: no reload.
    act(() => qc.setQueryData(['notifications', 'unread-count'], { unread_count: 0 }))
    expect(mocks.fetchRequests).toHaveBeenCalledTimes(1)
    act(() => qc.setQueryData(['notifications', 'unread-count'], { unread_count: 1 }))
    await waitFor(() => expect(mocks.fetchRequests).toHaveBeenCalledTimes(2))
  })
})
