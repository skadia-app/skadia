import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GeoArea, GeoDefaults } from '@/api/geodata'
import { ApiError } from '@/api/client'
import DerivedSettingsEditor from './DerivedSettingsEditor'
import { defaultsWithPolicy, makeArea } from './geodataTestData'

const mocks = vi.hoisted(() => ({ put: vi.fn(), addToast: vi.fn() }))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  putGeodataDefaults: mocks.put,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function renderEditor(defaults: GeoDefaults | undefined, areas?: GeoArea[]) {
  return render(<DerivedSettingsEditor defaults={defaults} areas={areas} />, { wrapper })
}

function optionNames(select: HTMLElement) {
  return within(select)
    .getAllByRole('option')
    .map(o => o.textContent)
}

describe('DerivedSettingsEditor', () => {
  beforeEach(() => {
    mocks.put.mockReset()
    mocks.put.mockImplementation(async (u: object) => ({ ...defaultsWithPolicy(), ...u }))
    mocks.addToast.mockReset()
  })

  it('offers only the values the server offers', () => {
    renderEditor(defaultsWithPolicy())
    expect(optionNames(screen.getByLabelText('Abgeleitete Daten neu bauen'))).toEqual(['Nur von Hand', 'Monatlich'])
    expect(optionNames(screen.getByLabelText('Routing-Segmente'))).toEqual(['Herunterladen'])
    expect(screen.getByLabelText('Abgeleitete Daten neu bauen')).toHaveValue('manual')
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('shows a stored value the server no longer offers as marked and not selectable', () => {
    renderEditor(defaultsWithPolicy({ derived_rebuild: 'with_updates' }))
    const select = screen.getByLabelText('Abgeleitete Daten neu bauen')
    expect(select).toHaveValue('with_updates')
    const stale = within(select).getByRole('option', {
      name: 'Mit jedem Update der Kartendaten (wird nicht mehr angeboten)',
    })
    expect(stale).toBeDisabled()
  })

  it('saves only the changed setting', async () => {
    renderEditor(defaultsWithPolicy())
    await userEvent.selectOptions(screen.getByLabelText('Abgeleitete Daten neu bauen'), 'monthly')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.put).toHaveBeenCalled())
    expect(mocks.put.mock.calls[0][0]).toEqual({ derived_rebuild: 'monthly' })
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'success', title: 'Einstellungen für abgeleitete Daten gespeichert' }),
    )
  })

  it('warns before switching the segments to building them here', async () => {
    renderEditor(defaultsWithPolicy({ offered: { derived_rebuild: ['manual'], brouter_mode: ['download', 'build'] } }))
    expect(screen.queryByText(/Heruntergeladene Segmente werden/)).not.toBeInTheDocument()
    await userEvent.selectOptions(screen.getByLabelText('Routing-Segmente'), 'build')
    expect(screen.getByText(/Heruntergeladene Segmente werden durch hier gebaute ersetzt/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.put).toHaveBeenCalled())
    expect(mocks.put.mock.calls[0][0]).toEqual({ brouter_mode: 'build' })
  })

  const allOffered = {
    derived_rebuild: ['manual', 'monthly', 'with_updates'],
    brouter_mode: ['download', 'build'],
    excluded: [{ derived_rebuild: 'with_updates', brouter_mode: 'build' }],
  } satisfies GeoDefaults['offered']
  const combinationHint = /geht nur mit heruntergeladenen Routing-Segmenten/

  it('disables building segments here while derived data follows every update, with a hint', async () => {
    renderEditor(defaultsWithPolicy({ derived_rebuild: 'with_updates', offered: allOffered }))
    const mode = screen.getByLabelText('Routing-Segmente')
    expect(within(mode).getByRole('option', { name: 'Auf diesem Server bauen' })).toBeDisabled()
    expect(within(mode).getByRole('option', { name: 'Herunterladen' })).toBeEnabled()
    expect(screen.getByText(combinationHint)).toBeInTheDocument()
    // Another choice for derived data lifts the restriction.
    await userEvent.selectOptions(screen.getByLabelText('Abgeleitete Daten neu bauen'), 'monthly')
    expect(within(mode).getByRole('option', { name: 'Auf diesem Server bauen' })).toBeEnabled()
    expect(screen.queryByText(combinationHint)).not.toBeInTheDocument()
  })

  it('disables following every update while segments are built here, with a hint', async () => {
    renderEditor(defaultsWithPolicy({ offered: allOffered }))
    const rebuild = screen.getByLabelText('Abgeleitete Daten neu bauen')
    expect(within(rebuild).getByRole('option', { name: 'Mit jedem Update der Kartendaten' })).toBeEnabled()
    expect(screen.queryByText(combinationHint)).not.toBeInTheDocument()
    await userEvent.selectOptions(screen.getByLabelText('Routing-Segmente'), 'build')
    expect(within(rebuild).getByRole('option', { name: 'Mit jedem Update der Kartendaten' })).toBeDisabled()
    expect(screen.getByText(combinationHint)).toBeInTheDocument()
  })

  it('shows the refused combination as a translated error', async () => {
    mocks.put.mockRejectedValueOnce(
      new ApiError(422, '{}', {
        error: 'value_combination_not_offered',
        details: { derived_rebuild: 'with_updates', brouter_mode: 'build' },
      }),
    )
    renderEditor(defaultsWithPolicy({ offered: allOffered }))
    await userEvent.selectOptions(screen.getByLabelText('Abgeleitete Daten neu bauen'), 'with_updates')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          message: expect.stringMatching(/^Diese Kombination wird nicht angeboten/),
        }),
      ),
    )
  })

  it('warns while segments are to be built here but no instance can build them', async () => {
    const unavailable = /kann keine Instanz, die die Kartenarbeit ausführt, Routing-Segmente bauen/
    renderEditor(
      defaultsWithPolicy({
        brouter_mode: 'build',
        segment_build: { available: false, recorded_at: '2026-12-08T03:00:00Z' },
      }),
    )
    const mode = screen.getByLabelText('Routing-Segmente')
    expect(mode).toHaveValue('build')
    expect(screen.getByText(unavailable)).toBeInTheDocument()
    await userEvent.selectOptions(mode, 'download')
    expect(screen.queryByText(unavailable)).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.put).toHaveBeenCalled())
    expect(mocks.put.mock.calls[0][0]).toEqual({ brouter_mode: 'download' })
  })

  it('does not warn when the instance running the map work can build segments', () => {
    renderEditor(
      defaultsWithPolicy({
        brouter_mode: 'build',
        segment_build: { available: true, recorded_at: '2026-12-08T03:00:00Z' },
        offered: { derived_rebuild: ['manual'], brouter_mode: ['download', 'build'] },
      }),
    )
    expect(screen.queryByText(/Routing-Segmente bauen\. Bis eine/)).not.toBeInTheDocument()
  })

  const buildOffered = defaultsWithPolicy({
    offered: { derived_rebuild: ['manual'], brouter_mode: ['download', 'build'] },
  })

  it('names the areas without map data before segments are built here and does not send the switch', async () => {
    const areas = [
      makeArea({ id: 'a', label: 'Testland Nord', label_default: false, features: ['routing_brouter'] }),
      makeArea({ id: 'b', label: 'Testland Süd', label_default: false, features: ['routing_brouter', 'elevation'] }),
      makeArea({ id: 'c', label: 'Testland Ost', label_default: false, features: ['osm_data', 'routing_brouter'] }),
      makeArea({
        id: 'd',
        label: 'Testland West',
        label_default: false,
        features: ['routing_brouter'],
        requested_ops: ['delete'],
      }),
    ]
    renderEditor(buildOffered, areas)
    await userEvent.selectOptions(screen.getByLabelText('Routing-Segmente'), 'build')
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Diese Gebiete haben „Routenplanung (BRouter)“ ohne Kartendaten: Testland Nord und Testland Süd.',
    )
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    await userEvent.selectOptions(screen.getByLabelText('Routing-Segmente'), 'download')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('names a single area without map data', async () => {
    renderEditor(buildOffered, [makeArea({ label: 'Testland', label_default: false, features: ['routing_brouter'] })])
    await userEvent.selectOptions(screen.getByLabelText('Routing-Segmente'), 'build')
    expect(screen.getByRole('alert')).toHaveTextContent(/^Das Gebiet Testland hat „Routenplanung \(BRouter\)“/)
  })

  it('names the areas the server reports when it refuses building here', async () => {
    mocks.put.mockRejectedValueOnce(
      new ApiError(422, '{}', {
        error: 'build_needs_map_data',
        details: {
          areas: [
            { id: 'x', label: 'Testland Nord' },
            { id: 'y', label: 'Testland Süd' },
          ],
        },
      }),
    )
    renderEditor(buildOffered, [])
    await userEvent.selectOptions(screen.getByLabelText('Routing-Segmente'), 'build')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          message: expect.stringMatching(/Ohne Kartendaten: Testland Nord und Testland Süd\.$/),
        }),
      ),
    )
  })

  it('shows nothing when the server reports no offered values', () => {
    const { container } = renderEditor({ features: ['osm_data'], auto_update: true })
    expect(container).toBeEmptyDOMElement()
  })
})
