import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GeoArea, GeoFeature, GeoPlan } from '@/api/geodata'
import AreaDialog from './AreaDialog'
import { ALL_CATEGORIES, CATALOG, makeArea, makePlan, planFilesystem } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  plan: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  fetchGeodataCatalog: vi.fn(async () => CATALOG),
  planGeodataChanges: mocks.plan,
  createGeoArea: mocks.create,
  updateGeoArea: mocks.update,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

const ALL: GeoFeature[] = ['osm_data', 'elevation', 'routing_brouter', 'routing_badrouter', 'coverage']
const PLAN_WAIT = { timeout: 3000 }

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function renderDialog(props: { mode?: 'add' | 'edit'; area?: GeoArea; offered?: GeoFeature[] } = {}) {
  const onClose = vi.fn()
  render(
    <AreaDialog
      mode={props.mode ?? 'add'}
      area={props.area}
      areas={props.area ? [props.area] : []}
      offered={props.offered ?? ALL}
      defaults={{ features: ['osm_data', 'elevation', 'routing_brouter', 'coverage'], auto_update: true }}
      allCategories={ALL_CATEGORIES}
      onClose={onClose}
    />,
    { wrapper },
  )
  return { onClose }
}

function checkbox(name: RegExp | string) {
  return screen.getByRole('checkbox', { name })
}

describe('AreaDialog', () => {
  beforeEach(() => {
    mocks.plan.mockReset()
    mocks.plan.mockImplementation(async () => makePlan())
    mocks.create.mockReset()
    mocks.create.mockImplementation(async () => makeArea({ id: 'region-b', label: 'Region B' }))
    mocks.update.mockReset()
    mocks.update.mockImplementation(async () => makeArea())
    mocks.addToast.mockReset()
  })

  it('lists catalogue regions with installed ones marked and not selectable, filtered by search and continent', async () => {
    renderDialog()
    const installed = await screen.findByRole('radio', { name: /Region A/ })
    expect(installed).toBeDisabled()
    expect(screen.getByText('bereits vorhanden')).toBeInTheDocument()
    await userEvent.selectOptions(screen.getByLabelText('Kontinent'), 'Asia')
    expect(screen.queryByRole('radio', { name: /Region B/ })).not.toBeInTheDocument()
    expect(screen.getByRole('radio', { name: /Region C/ })).toBeInTheDocument()
    await userEvent.selectOptions(screen.getByLabelText('Kontinent'), '')
    await userEvent.type(screen.getByLabelText('Region suchen'), 'region b')
    expect(screen.getByRole('radio', { name: /Region B/ })).toBeInTheDocument()
    expect(screen.queryByRole('radio', { name: /Region C/ })).not.toBeInTheDocument()
  })

  it('starts from the server standard and applies the presets', async () => {
    renderDialog()
    await screen.findByRole('radio', { name: /Region B/ })
    expect(checkbox(/^Kartendaten/)).toBeChecked()
    expect(checkbox(/^Routenplanung mit Vorschlägen/)).not.toBeChecked()
    expect(checkbox(/^Automatisch aktuell halten/)).toBeChecked()

    await userEvent.click(screen.getByRole('button', { name: 'Nur Auswertung' }))
    expect(checkbox(/^Kartendaten/)).toBeChecked()
    expect(checkbox(/^Höhendaten/)).toBeChecked()
    expect(checkbox(/^Routenplanung \(BRouter\)/)).not.toBeChecked()
    expect(checkbox(/^Umgebungsdaten/)).not.toBeChecked()
    expect(checkbox(/^Automatisch aktuell halten/)).not.toBeChecked()

    await userEvent.click(screen.getByRole('button', { name: 'Nur Routing' }))
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    expect(checkbox(/^Kartendaten/)).not.toBeChecked()
    // "Nur Routing" leaves the automatic updates switch alone.
    expect(checkbox(/^Automatisch aktuell halten/)).not.toBeChecked()

    await userEvent.click(screen.getByRole('button', { name: 'Alles (Server-Standard)' }))
    expect(checkbox(/^Umgebungsdaten/)).toBeChecked()
    expect(checkbox(/^Automatisch aktuell halten/)).toBeChecked()
  })

  it('adds requirements and locks a required feature while a dependent one is selected', async () => {
    renderDialog()
    await screen.findByRole('radio', { name: /Region B/ })
    await userEvent.click(screen.getByRole('button', { name: 'Nur Routing' }))
    await userEvent.click(checkbox(/^Routenplanung mit Vorschlägen/))
    expect(checkbox(/^Kartendaten/)).toBeChecked()
    expect(checkbox(/^Höhendaten/)).toBeChecked()
    expect(checkbox(/^Umgebungsdaten/)).toBeChecked()
    expect(checkbox(/^Kartendaten/)).toBeDisabled()
    expect(checkbox(/^Umgebungsdaten/)).toBeDisabled()
    await userEvent.click(checkbox(/^Routenplanung mit Vorschlägen/))
    expect(checkbox(/^Umgebungsdaten/)).toBeEnabled()
    expect(checkbox(/^Kartendaten/)).toBeDisabled()
  })

  it('offers only the features this server offers', async () => {
    renderDialog({ offered: ['routing_brouter'] })
    await screen.findByRole('radio', { name: /Region B/ })
    expect(screen.queryByRole('checkbox', { name: /^Kartendaten/ })).not.toBeInTheDocument()
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    expect(screen.getByRole('button', { name: 'Nur Auswertung' })).toBeDisabled()
  })

  it('shows the plan of the chosen region and adds the area', async () => {
    const { onClose } = renderDialog()
    await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
    expect(await screen.findByText(/Download 380 MB/, undefined, PLAN_WAIT)).toBeInTheDocument()
    expect(mocks.plan).toHaveBeenLastCalledWith([
      {
        op: 'add',
        id: 'region-b',
        area: {
          kind: 'catalog',
          region_id: 'region-b',
          features: ['osm_data', 'elevation', 'routing_brouter', 'coverage'],
          auto_update: true,
        },
      },
    ])
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled())
    await userEvent.click(add)
    await waitFor(() =>
      expect(mocks.create).toHaveBeenCalledWith({
        kind: 'catalog',
        region_id: 'region-b',
        features: ['osm_data', 'elevation', 'routing_brouter', 'coverage'],
        auto_update: true,
      }),
    )
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('blocks adding when the plan does not fit until "Trotzdem starten" is confirmed', async () => {
    const tight: GeoPlan = makePlan({
      ok: false,
      totals: {
        download_bytes: 380 * 1024 * 1024,
        filesystems: [
          planFilesystem({
            volumes: ['osm'],
            need_bytes: 20 * 1024 ** 3,
            free_bytes: 5 * 1024 ** 3,
            missing_bytes: 16 * 1024 ** 3,
            ok: false,
          }),
        ],
        database_bytes: 0,
      },
    })
    mocks.plan.mockImplementation(async () => tight)
    renderDialog()
    await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
    expect(await screen.findByText(/es fehlen 16 GB/, undefined, PLAN_WAIT)).toBeInTheDocument()
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    expect(add).toBeDisabled()
    await userEvent.click(screen.getByLabelText(/Trotzdem starten/))
    expect(add).toBeEnabled()
    await userEvent.click(add)
    await waitFor(() => expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ ignore_disk_check: true })))
  })

  it('sends an explicit category list and names what a deselected category disables', async () => {
    renderDialog()
    await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Erweitert: Kategorien' }))
    await userEvent.click(checkbox('Alle Kategorien'))
    await userEvent.click(checkbox('Gipfel'))
    expect(screen.getByText('27 von 28 Kategorien')).toBeInTheDocument()
    expect(screen.getByText('Ohne Gipfel fehlen Daten für: Gipfelsammlung')).toBeInTheDocument()
    await screen.findByText(/Download 380 MB/, undefined, PLAN_WAIT)
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled())
    await userEvent.click(add)
    await waitFor(() => expect(mocks.create).toHaveBeenCalled())
    expect(mocks.create.mock.calls[0][0].categories).toHaveLength(27)
    expect(mocks.create.mock.calls[0][0].categories).not.toContain('summits')
  })

  it('edits functions with a prefilled dialog and needs no plan for automatic updates alone', async () => {
    const area = makeArea()
    renderDialog({ mode: 'edit', area })
    expect(screen.getByRole('heading', { name: 'Funktionen ändern – Region A' })).toBeInTheDocument()
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    await userEvent.click(checkbox(/^Automatisch aktuell halten/))
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledWith('region-a', { auto_update: false }, false))
    expect(mocks.plan).not.toHaveBeenCalled()
  })

  it('asks before removing the map data and sends the confirmation', async () => {
    const area = makeArea({ features: ['osm_data', 'elevation'] })
    mocks.plan.mockImplementation(async () =>
      makePlan({
        areas: [
          {
            id: 'region-a',
            seconds: 60,
            basis: 'default',
            steps: [{ step: 'osm_remove', volumes: [], basis: 'default' }],
          },
        ],
      }),
    )
    renderDialog({ mode: 'edit', area })
    await userEvent.click(checkbox(/^Kartendaten/))
    expect(screen.getByText('Ohne Kartendaten werden die Kartendaten dieses Gebiets gelöscht.')).toBeInTheDocument()
    expect(await screen.findByText('Kartendaten entfernen', undefined, PLAN_WAIT)).toBeInTheDocument()
    const save = screen.getByRole('button', { name: 'Speichern' })
    await waitFor(() => expect(save).toBeEnabled())
    await userEvent.click(save)
    const confirm = await screen.findByRole('button', { name: 'Kartendaten löschen' })
    expect(mocks.update).not.toHaveBeenCalled()
    await userEvent.click(confirm)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledWith('region-a', { features: ['elevation'] }, true))
  })

  it('shows a rejected request in the dialog', async () => {
    const { ApiError } = await import('@/api/client')
    mocks.create.mockRejectedValue(new ApiError(409, '{}', { error: 'area_exists' }))
    renderDialog()
    await userEvent.click(await screen.findByRole('radio', { name: /Region B/ }))
    await screen.findByText(/Download 380 MB/, undefined, PLAN_WAIT)
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled())
    await userEvent.click(add)
    const dialog = screen.getAllByRole('dialog')[0]
    expect(await within(dialog).findByText('Dieses Gebiet gibt es bereits.')).toBeInTheDocument()
  })
})
