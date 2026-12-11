import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import AreaRequestDialog from './AreaRequestDialog'
import { CATALOG, capabilitiesWith } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  caps: null as unknown,
  create: vi.fn(),
  available: vi.fn(),
  regions: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  createGeoAreaRequest: mocks.create,
  fetchAvailableGeoAreas: mocks.available,
  fetchRequestableRegions: mocks.regions,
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

async function renderRectangle() {
  const { onClose } = renderDialog()
  await userEvent.click(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' }))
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
    mocks.regions.mockReset()
    // The catalogue as users get it: no size and no source state, the
    // functions of a region that is an area already.
    mocks.regions.mockResolvedValue(
      CATALOG.filter(c => !c.source_missing).map(({ size_mb: _size, source_missing: _missing, ...rest }) => ({
        ...rest,
        area_features: rest.installed ? ['osm_data', 'elevation'] : [],
      })),
    )
    mocks.addToast.mockReset()
  })

  it('sends a rectangle with the analysis functions and a trimmed note', async () => {
    const { onClose } = await renderRectangle()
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
    await renderRectangle()
    expect(screen.queryByRole('checkbox', { name: /Höhendaten/ })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    await waitFor(() => expect(mocks.create).toHaveBeenCalled())
    expect(mocks.create).toHaveBeenCalledWith({ kind: 'bbox', bbox: RECT, features: ['osm_data'] })
  })

  it('draws the existing areas for orientation', async () => {
    await renderRectangle()
    await waitFor(() => expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-areas', 'Region A'))
  })

  it('does not send without a function', async () => {
    await renderRectangle()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(screen.getByRole('checkbox', { name: /^Höhendaten/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: /^Kartendaten/ }))
    expect(send()).toBeDisabled()
  })

  it('explains the pending limit and keeps the dialog open', async () => {
    mocks.create.mockRejectedValue(new ApiError(409, '{}', { error: 'request_limit' }))
    const { onClose } = await renderRectangle()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    expect(await screen.findByRole('alert')).toHaveTextContent('Du hast schon 3 offene Anfragen.')
    expect(onClose).not.toHaveBeenCalled()
  })

  it('explains the rate limit and a switched-off server', async () => {
    mocks.create.mockRejectedValueOnce(new ApiError(429, '{}', { error: 'request_rate' }))
    await renderRectangle()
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

  it('starts the picker at the limit of the server', async () => {
    renderDialog(9)
    await userEvent.click(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' }))
    expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-max', '9')
  })

  it('names the broken rectangle rule and teaches the picker a limit changed since', async () => {
    mocks.create.mockRejectedValue(
      new ApiError(422, '{}', { error: 'bbox_invalid', details: { rule: 'area', max_sq_deg: 0.01 } }),
    )
    await renderRectangle()
    expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-max', '400')
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    expect(await screen.findByRole('alert')).toHaveTextContent('Quadratgrad groß, erlaubt sind höchstens')
    expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-max', '0.01')
  })

  it('shows the note limit', async () => {
    mocks.create.mockRejectedValue(new ApiError(422, '{}', { error: 'note_too_long', details: { max: 1000 } }))
    await renderRectangle()
    await userEvent.click(screen.getByRole('button', { name: 'draw' }))
    await userEvent.click(send())
    expect(await screen.findByRole('alert')).toHaveTextContent('höchstens 1000 Zeichen')
  })
  describe('catalogue region', () => {
    it('starts on the region list and sends the chosen region with the analysis functions', async () => {
      const { onClose } = renderDialog()
      expect(screen.getByRole('tab', { name: 'Land wählen' })).toHaveAttribute('aria-selected', 'true')
      expect(send()).toBeDisabled()
      await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
      expect(screen.getByText('Ausgewählt: Region B')).toBeInTheDocument()
      await userEvent.click(send())
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create).toHaveBeenCalledWith({
        kind: 'catalog',
        region_id: 'region-b',
        features: ['osm_data', 'elevation'],
      })
      await waitFor(() => expect(onClose).toHaveBeenCalled())
    })

    it('asks for one region at a time with radio buttons', async () => {
      renderDialog()
      await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
      expect(screen.queryAllByRole('checkbox', { name: /Region/ })).toHaveLength(0)
      const other = CATALOG.find(c => !c.installed && !c.source_missing && c.id !== 'region-b')
      expect(other).toBeDefined()
      const byValue = (id?: string) =>
        screen.getAllByRole('radio').find(c => (c as HTMLInputElement).value === id) as HTMLInputElement
      await userEvent.click(byValue(other?.id))
      expect(byValue(other?.id)).toBeChecked()
      expect(screen.getByRole('radio', { name: /Region B/ })).not.toBeChecked()
    })

    it('lets a region that is an area already be chosen for the functions it lacks', async () => {
      renderDialog()
      const installed = await screen.findByRole('radio', { name: /Region A/ })
      expect(screen.getByText('schon ein Gebiet')).toBeInTheDocument()
      await userEvent.click(installed)
      // The area has map and elevation data, the start of the dialog: nothing to ask for yet.
      expect(screen.getByRole('status')).toHaveTextContent('Dieses Gebiet hat schon: Kartendaten und Höhendaten.')
      expect(send()).toBeDisabled()
      await userEvent.click(screen.getByRole('checkbox', { name: /^Routenplanung \(BRouter\)/ }))
      expect(send()).toBeEnabled()
      await userEvent.click(send())
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toMatchObject({ kind: 'catalog', region_id: 'region-a' })
    })

    it('explains a duplicate and a region that has every function', async () => {
      mocks.create.mockRejectedValueOnce(new ApiError(409, '{}', { error: 'request_duplicate' }))
      renderDialog()
      await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
      await userEvent.click(send())
      expect(await screen.findByRole('alert')).toHaveTextContent('schon eine offene Anfrage')

      mocks.create.mockRejectedValueOnce(
        new ApiError(422, '{}', { error: 'features_already_available', details: { features: ['osm_data'] } }),
      )
      await userEvent.click(send())
      await waitFor(() =>
        expect(screen.getByRole('alert')).toHaveTextContent('schon alles, was du angefragt hast: Kartendaten.'),
      )
    })

    it('never offers a region without a source', async () => {
      renderDialog()
      await screen.findByRole('radio', { name: /Region B/ })
      expect(screen.queryByRole('radio', { name: /San Marino/ })).not.toBeInTheDocument()
    })

    it('keeps the chosen region and the note when switching to the rectangle and back', async () => {
      renderDialog()
      await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
      await userEvent.type(screen.getByRole('textbox', { name: /Notiz für die Admins/ }), 'Hello')
      await userEvent.click(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' }))
      expect(send()).toBeDisabled()
      await userEvent.click(screen.getByRole('tab', { name: 'Land wählen' }))
      expect(screen.getByRole('radio', { name: /Region B/ })).toBeChecked()
      expect(screen.getByRole('textbox', { name: /Notiz für die Admins/ })).toHaveValue('Hello')
    })

    it('says when the server no longer knows the region and reloads the catalogue', async () => {
      mocks.create.mockRejectedValue(new ApiError(422, '{}', { error: 'unknown_region' }))
      renderDialog()
      await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
      await userEvent.click(send())
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Diese Region gibt es im Katalog nicht oder nicht mehr.',
      )
      await waitFor(() => expect(mocks.regions).toHaveBeenCalledTimes(2))
    })
  })
})
