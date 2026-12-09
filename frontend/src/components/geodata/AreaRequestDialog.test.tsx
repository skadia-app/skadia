import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import AreaRequestDialog from './AreaRequestDialog'
import { capabilitiesWith } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  caps: null as unknown,
  create: vi.fn(),
  available: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  createGeoAreaRequest: mocks.create,
  fetchAvailableGeoAreas: mocks.available,
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.caps, isLoading: false }),
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

// The map itself is tested in BBoxPicker.test.tsx; a stand-in reports its props and emits rectangles.
vi.mock('@/lib/maplibre', () => ({}))
vi.mock('@/hooks/useBaseMapStyle', () => ({ useBaseMapStyle: () => ({ style: null, styleKey: null }) }))
vi.mock('./BBoxPicker', async importOriginal => ({
  ...(await importOriginal<typeof import('./BBoxPicker')>()),
  default: (props: {
    value: unknown
    onChange: (b: unknown) => void
    areas?: { label: string }[]
    maxSqDeg: number
  }) => (
    <div
      data-testid="bbox-picker"
      data-max={props.maxSqDeg}
      data-areas={(props.areas ?? []).map(a => a.label).join('|')}
    >
      <button type="button" onClick={() => props.onChange(RECT)}>
        draw
      </button>
    </div>
  ),
}))

const RECT = { min_lon: 6, min_lat: 49.6, max_lon: 6.2, max_lat: 49.8 }

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function renderDialog(maxSqDeg = 400) {
  const onClose = vi.fn()
  render(<AreaRequestDialog maxPending={3} maxSqDeg={maxSqDeg} onClose={onClose} />, { wrapper })
  return { onClose }
}

const send = () => screen.getByRole('button', { name: 'Anfrage senden' })

describe('AreaRequestDialog', () => {
  beforeEach(() => {
    mocks.caps = capabilitiesWith(['osm_import', 'dem_correction', 'brouter_segment_download'])
    mocks.create.mockReset()
    mocks.create.mockResolvedValue({ id: 'r1' })
    mocks.available.mockReset()
    mocks.available.mockResolvedValue([
      { label: 'Region A', kind: 'catalog', features: ['osm_data'], source_timestamp: null, cells: RECT },
    ])
    mocks.addToast.mockReset()
  })

  it('sends a rectangle with the analysis functions and a trimmed note', async () => {
    const { onClose } = renderDialog()
    expect(send()).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    expect(send()).toBeEnabled()
    await userEvent.type(screen.getByRole('textbox', { name: /Notiz für die Admins/ }), '  For my tours ')
    await userEvent.click(send())

    await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
    expect(mocks.create).toHaveBeenCalledWith({
      kind: 'bbox',
      bbox: RECT,
      features: ['osm_data', 'elevation'],
      note: 'For my tours',
    })
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success', title: 'Anfrage gesendet' }))
  })

  it('leaves the note out when empty and offers only the functions the server provides', async () => {
    mocks.caps = capabilitiesWith(['osm_import'])
    renderDialog()
    expect(screen.queryByRole('checkbox', { name: /Höhendaten/ })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    await waitFor(() => expect(mocks.create).toHaveBeenCalled())
    expect(mocks.create).toHaveBeenCalledWith({ kind: 'bbox', bbox: RECT, features: ['osm_data'] })
  })

  it('draws the existing areas for orientation', async () => {
    renderDialog()
    await waitFor(() => expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-areas', 'Region A'))
  })

  it('does not send without a function', async () => {
    renderDialog()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(screen.getByRole('checkbox', { name: /^Höhendaten/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: /^Kartendaten/ }))
    expect(send()).toBeDisabled()
  })

  it('explains the pending limit and keeps the dialog open', async () => {
    mocks.create.mockRejectedValue(new ApiError(409, '{}', { error: 'request_limit' }))
    const { onClose } = renderDialog()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    expect(await screen.findByRole('alert')).toHaveTextContent('Du hast schon 3 offene Anfragen.')
    expect(onClose).not.toHaveBeenCalled()
  })

  it('explains the rate limit and a switched-off server', async () => {
    mocks.create.mockRejectedValueOnce(new ApiError(429, '{}', { error: 'request_rate' }))
    renderDialog()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    expect(await screen.findByRole('alert')).toHaveTextContent('in den letzten 24 Stunden')

    mocks.create.mockRejectedValueOnce(new ApiError(403, '{}', { error: 'requests_disabled' }))
    await userEvent.click(send())
    await waitFor(() =>
      expect(screen.getByRole('alert')).toHaveTextContent(
        'Neue Anfragen sind auf diesem Server derzeit ausgeschaltet.',
      ),
    )
  })

  it('names the broken rectangle rule and teaches the picker the limit of the server', async () => {
    mocks.create.mockRejectedValue(
      new ApiError(422, '{}', { error: 'bbox_invalid', details: { rule: 'area', max_sq_deg: 0.01 } }),
    )
    renderDialog()
    expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-max', '400')
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    expect(await screen.findByRole('alert')).toHaveTextContent('Quadratgrad groß, erlaubt sind höchstens')
    expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-max', '0.01')
  })

  it('shows the note limit', async () => {
    mocks.create.mockRejectedValue(new ApiError(422, '{}', { error: 'note_too_long', details: { max: 1000 } }))
    renderDialog()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    expect(await screen.findByRole('alert')).toHaveTextContent('höchstens 1000 Zeichen')
  })
})
