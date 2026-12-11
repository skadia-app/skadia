import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { GeoArea, GeoFeature } from '@/api/geodata'
import PlanChangeDialog, { plannedChangeRequest } from './PlanChangeDialog'
import { makeArea } from './geodataTestData'

const mocks = vi.hoisted(() => ({ plan: vi.fn(), addToast: vi.fn() }))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  planGeoAreaChange: mocks.plan,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

const ALL: GeoFeature[] = ['osm_data', 'elevation', 'routing_brouter', 'routing_badrouter', 'coverage']
// 23:30 UTC on 8 December is already 9 December in Berlin: the earliest day is 10 December.
const NOW = new Date('2026-12-08T23:30:00Z')

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function renderDialog(area: GeoArea = makeArea(), areas: GeoArea[] = [area], offered: GeoFeature[] = ALL) {
  const onClose = vi.fn()
  render(
    <PlanChangeDialog
      area={area}
      areas={areas}
      offered={offered}
      timeZone="Europe/Berlin"
      now={NOW}
      onClose={onClose}
    />,
    { wrapper },
  )
  return { onClose }
}

function checkbox(name: RegExp) {
  return screen.getByRole('checkbox', { name })
}

describe('plannedChangeRequest', () => {
  const area = makeArea({ features: ['osm_data', 'elevation', 'routing_brouter'], auto_update: true })

  it('colours every checkbox with the chosen accent', () => {
    renderDialog()
    const boxes = screen.getAllByRole('checkbox')
    expect(boxes.length).toBeGreaterThan(0)
    for (const box of boxes) expect(box).toHaveClass('accent-accent-DEFAULT')
  })

  it('sends the feature delta against the area and automatic updates only when they change', () => {
    expect(plannedChangeRequest(area, '2027-07-15', 'features', ['osm_data', 'elevation', 'coverage'], true)).toEqual({
      date: '2027-07-15',
      add_features: ['coverage'],
      remove_features: ['routing_brouter'],
    })
    expect(plannedChangeRequest(area, '2027-07-15', 'features', area.features, false)).toEqual({
      date: '2027-07-15',
      auto_update: false,
    })
    expect(plannedChangeRequest(area, '2027-07-15', 'features', area.features, true)).toBeNull()
  })

  it('sends the detail level of the offline map when it is added or changes', () => {
    const offline = makeArea({ features: ['osm_data', 'offline_map'], offline_detail: 13 })
    expect(plannedChangeRequest(offline, '2027-07-15', 'features', offline.features, true, 13)).toBeNull()
    expect(plannedChangeRequest(offline, '2027-07-15', 'features', offline.features, true, 12)).toEqual({
      date: '2027-07-15',
      offline_detail: 12,
    })
    expect(plannedChangeRequest(area, '2027-07-15', 'features', [...area.features, 'offline_map'], true, 11)).toEqual({
      date: '2027-07-15',
      add_features: ['offline_map'],
      offline_detail: 11,
    })
    // Without the feature there is no level to send.
    expect(plannedChangeRequest(offline, '2027-07-15', 'features', ['osm_data'], true, 12)).toEqual({
      date: '2027-07-15',
      remove_features: ['offline_map'],
    })
  })

  it('leaves automatic updates out when the map data goes, and sends only the removal of the area', () => {
    expect(plannedChangeRequest(area, '2027-07-15', 'features', ['elevation'], false)).toEqual({
      date: '2027-07-15',
      remove_features: ['osm_data', 'routing_brouter'],
    })
    expect(plannedChangeRequest(area, '2027-07-15', 'delete', ['elevation'], false)).toEqual({
      date: '2027-07-15',
      delete: true,
    })
  })
})

describe('PlanChangeDialog', () => {
  beforeEach(() => {
    mocks.plan.mockReset()
    mocks.plan.mockImplementation(async () => ({ id: 'pc-1', run_at: '2027-07-14T22:00:00Z' }))
    mocks.addToast.mockReset()
  })

  it('starts tomorrow in the zone of the tasks with the area as it is', () => {
    renderDialog()
    expect(screen.getByRole('heading', { name: 'Änderung planen – Region A' })).toBeInTheDocument()
    const date = screen.getByLabelText('Tag')
    expect(date).toHaveValue('2026-12-10')
    expect(date).toHaveAttribute('min', '2026-12-10')
    expect(screen.getByText(/0:00 Uhr, Zeitzone Europe\/Berlin/)).toBeInTheDocument()
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    expect(screen.getByText('Wähle, was sich ändern soll.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Änderung planen' })).toBeDisabled()
  })

  it('plans a feature change for the chosen day', async () => {
    const { onClose } = renderDialog()
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: '2027-07-15' } })
    await userEvent.click(checkbox(/^Routenplanung \(BRouter\)/))
    await userEvent.click(checkbox(/^Umgebungsdaten/))
    expect(
      screen.getByText('Am 15.07.2027: Umgebungsdaten hinzufügen und Routenplanung (BRouter) entfernen'),
    ).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Änderung planen' }))
    await waitFor(() =>
      expect(mocks.plan).toHaveBeenCalledWith('region-a', {
        date: '2027-07-15',
        add_features: ['coverage'],
        remove_features: ['routing_brouter'],
      }),
    )
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'success', title: 'Änderung für den 15.07.2027 geplant.' }),
    )
    expect(onClose).toHaveBeenCalled()
  })

  it('offers the detail level of the offline map and plans a change of it', async () => {
    renderDialog(makeArea({ features: ['osm_data', 'offline_map'], offline_detail: 13 }), undefined, [
      ...ALL,
      'offline_map',
    ])
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: '2027-07-15' } })
    const detail = screen.getByLabelText('Detailstufe')
    expect(detail).toHaveValue('13')
    await userEvent.selectOptions(detail, '12')
    expect(screen.getByText('Am 15.07.2027: Detailstufe der Offline-Karte auf Stufe 12 setzen')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Änderung planen' }))
    await waitFor(() => expect(mocks.plan).toHaveBeenCalledWith('region-a', { date: '2027-07-15', offline_detail: 12 }))
  })

  it('shows no detail level without the offline map', () => {
    renderDialog()
    expect(screen.queryByLabelText('Detailstufe')).not.toBeInTheDocument()
  })

  it('refuses a day that has begun already', () => {
    renderDialog()
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: '2026-12-09' } })
    expect(screen.getByRole('alert')).toHaveTextContent('Wähle einen Tag ab 10.12.2026.')
    expect(screen.getByRole('button', { name: /Änderung planen/ })).toBeDisabled()
  })

  it('confirms a planned removal like an immediate one, naming the freed map file', async () => {
    const area = makeArea()
    renderDialog(area)
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: '2027-07-15' } })
    await userEvent.click(screen.getByRole('radio', { name: 'Gebiet entfernen' }))
    expect(screen.queryByRole('checkbox', { name: /^Kartendaten/ })).not.toBeInTheDocument()
    expect(screen.getByText('Am 15.07.2027: Gebiet entfernen')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Änderung planen …' }))
    expect(screen.getByRole('heading', { name: 'Region A am 15.07.2027 entfernen?' })).toBeInTheDocument()
    // Each sentence group is a paragraph of its own, never one joined string.
    expect(screen.getByText('Die Kartendatei (690,5 MB) wird gelöscht.').tagName).toBe('P')
    expect(screen.getByText('Die Angaben zu den Dateien beschreiben den heutigen Stand.').tagName).toBe('P')
    expect(mocks.plan).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Entfernen am 15.07.2027 planen' }))
    await waitFor(() => expect(mocks.plan).toHaveBeenCalledWith('region-a', { date: '2027-07-15', delete: true }))
  })

  it('asks before planning to delete the map data', async () => {
    renderDialog(makeArea({ features: ['osm_data', 'elevation'] }))
    await userEvent.click(checkbox(/^Kartendaten/))
    expect(screen.getByText('Ohne Kartendaten werden die Kartendaten dieses Gebiets gelöscht.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Änderung planen …' }))
    expect(screen.getByRole('heading', { name: 'Kartendaten von Region A am 10.12.2026 löschen?' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Löschen am 10.12.2026 planen' }))
    await waitFor(() =>
      expect(mocks.plan).toHaveBeenCalledWith('region-a', { date: '2026-12-10', remove_features: ['osm_data'] }),
    )
  })

  it('names why the server refuses the change', async () => {
    mocks.plan.mockRejectedValue(new ApiError(409, 'Conflict', { error: 'planned_change_exists' }))
    const { onClose } = renderDialog()
    await userEvent.click(checkbox(/^Automatisch aktuell halten/))
    await userEvent.click(screen.getByRole('button', { name: 'Änderung planen' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Für dieses Gebiet ist an diesem Tag schon eine Änderung geplant.',
    )
    expect(onClose).not.toHaveBeenCalled()
  })
})
