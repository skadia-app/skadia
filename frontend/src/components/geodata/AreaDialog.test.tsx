import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GeoArea, GeoFeature, GeoPlan, GeoPlanOffline } from '@/api/geodata'
import { i18n } from '@/i18n/i18n'
import CatalogRegionList from './CatalogRegionList'
import AreaTable, { areaUpdateAction } from './AreaTable'
import { areaName, regionName } from './geodataLabels'
import AreaDialog, { type AreaDialogRequest } from './AreaDialog'
import { ALL_CATEGORIES, CATALOG, makeArea, makePlan, planFilesystem } from './geodataTestData'

const mocks = vi.hoisted(() => ({
  settings: vi.fn(),
  plan: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  planChange: vi.fn(),
  approve: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  fetchGeodataCatalog: vi.fn(async () => CATALOG),
  planGeodataChanges: mocks.plan,
  createGeoArea: mocks.create,
  updateGeoArea: mocks.update,
  planGeoAreaChange: mocks.planChange,
  approveGeoAreaRequest: mocks.approve,
}))

vi.mock('@/api/adminSettings', () => ({ getAdminSettings: mocks.settings }))

// The map itself is tested in BBoxPicker.test.tsx; here a stand-in reports
// its props and emits rectangles.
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
      data-value={JSON.stringify(props.value)}
      data-areas={(props.areas ?? []).map(a => a.label).join('|')}
    >
      <button type="button" onClick={() => props.onChange(SMALL_RECT)}>
        draw small
      </button>
      <button type="button" onClick={() => props.onChange(LARGE_RECT)}>
        draw large
      </button>
    </div>
  ),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

const SMALL_RECT = { min_lon: 10.5, min_lat: 45.5, max_lon: 11, max_lat: 46 }
const LARGE_RECT = { min_lon: 10, min_lat: 45, max_lon: 13, max_lat: 47 }

const ALL: GeoFeature[] = ['osm_data', 'elevation', 'routing_brouter', 'routing_badrouter', 'coverage']
const PLAN_WAIT = { timeout: 3000 }

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function renderDialog(
  props: {
    mode?: 'add' | 'edit'
    area?: GeoArea
    offered?: GeoFeature[]
    initialBBox?: typeof SMALL_RECT
    initialBBoxClamped?: boolean
    initialBBoxOrigin?: 'data' | 'activities' | 'link' | 'request'
    initialTab?: 'catalog' | 'bbox'
    request?: AreaDialogRequest
    initialRectLabel?: string
    initialRegionIds?: string[]
    initialPreset?: 'all' | 'analysis' | 'routing'
    brouterMode?: 'download' | 'build'
    timeZone?: string | null
  } = {},
) {
  const onClose = vi.fn()
  render(
    <AreaDialog
      mode={props.mode ?? 'add'}
      area={props.area}
      areas={props.area ? [props.area] : []}
      offered={props.offered ?? ALL}
      defaults={{
        features: ['osm_data', 'elevation', 'routing_brouter', 'coverage'],
        auto_update: true,
        brouter_mode: props.brouterMode,
      }}
      allCategories={ALL_CATEGORIES}
      initialBBox={props.initialBBox}
      initialBBoxClamped={props.initialBBoxClamped}
      initialBBoxOrigin={props.initialBBoxOrigin}
      initialTab={props.initialTab}
      request={props.request}
      initialRectLabel={props.initialRectLabel}
      initialRegionIds={props.initialRegionIds}
      initialPreset={props.initialPreset}
      timeZone={props.timeZone === undefined ? 'Europe/Berlin' : props.timeZone}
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
    mocks.settings.mockReset()
    mocks.settings.mockResolvedValue({ geodata: { max_bbox_sq_deg: { value: '4', source: 'db' } } })
    mocks.plan.mockReset()
    mocks.plan.mockImplementation(async () => makePlan())
    mocks.create.mockReset()
    mocks.create.mockImplementation(async () => makeArea({ id: 'region-b', label: 'Region B' }))
    mocks.update.mockReset()
    mocks.update.mockImplementation(async () => makeArea())
    mocks.planChange.mockReset()
    mocks.planChange.mockImplementation(async () => ({ id: 'pc-1', run_at: '2099-07-14T22:00:00Z', delete: true }))
    mocks.approve.mockReset()
    mocks.approve.mockResolvedValue(undefined)
    mocks.addToast.mockReset()
  })

  it('keeps local and alternate names searchable while localizing catalogue defaults in all languages', async () => {
    const name = 'Østlandet (Eastern Norway)'
    const entry = { ...CATALOG[3], id: 'ostlandet', name, label: name }
    const area = {
      kind: 'catalog' as const,
      label: 'Østlandet<br />(Eastern Norway)',
      region_id: entry.id,
      label_default: true,
    }
    for (const language of ['de', 'en', 'fr', 'it', 'es']) {
      await act(async () => {
        await i18n.changeLanguage(language)
      })
      const { unmount } = render(
        <CatalogRegionList catalog={[entry]} loading={false} selected={[]} onChange={vi.fn()} />,
      )
      const search = screen.getByRole('searchbox')
      for (const query of ['Østlandet', 'Eastern Norway']) {
        fireEvent.change(search, { target: { value: query } })
        expect(screen.getByRole('checkbox')).toHaveAccessibleName(new RegExp(`^${areaName(area)}`))
      }
      expect(regionName({ id: 'other', name: area.label })).toBe(name)
      expect(areaName({ ...area, label_default: false, label: 'Custom' })).toBe('Custom')
      unmount()
    }
    await i18n.changeLanguage('de')
  })

  it('adds map data to BRouter routing while segments are built on the server', async () => {
    renderDialog({ brouterMode: 'build' })
    await userEvent.click(screen.getByRole('button', { name: 'Nur Routing' }))
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    expect(checkbox(/^Kartendaten/)).toBeChecked()
    expect(checkbox(/^Kartendaten/)).toBeDisabled()
    expect(screen.getAllByText(/Wird gebraucht von: .*Routenplanung \(BRouter\)/).length).toBeGreaterThan(0)
    // The help says where the segments come from.
    expect(screen.getByText(/Routing-Segmente werden auf diesem Server aus den Kartendaten/)).toBeInTheDocument()
    expect(screen.queryByText('Routing-Segmente werden heruntergeladen.')).not.toBeInTheDocument()
  })

  it('keeps BRouter routing on its own while segments are downloaded', async () => {
    renderDialog({ brouterMode: 'download' })
    await userEvent.click(screen.getByRole('button', { name: 'Nur Routing' }))
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    expect(checkbox(/^Kartendaten/)).not.toBeChecked()
    expect(screen.getByText('Routing-Segmente werden heruntergeladen.')).toBeInTheDocument()
  })

  it('groups countries by continent with collections apart and without entries no longer available', async () => {
    renderDialog()
    const installed = await screen.findByRole('checkbox', { name: /Region A/ })
    expect(installed).toBeDisabled()
    expect(screen.getByText('bereits vorhanden')).toBeInTheDocument()
    const groups = screen
      .getAllByRole('list')
      .map(l => l.getAttribute('aria-labelledby'))
      .filter(id => id !== null)
    const titles = groups.map(id => document.getElementById(id ?? '')?.textContent)
    expect(titles).toEqual(['Asien', 'Europa', 'Russland', 'Große Zusammenstellungen'])
    const europe = within(screen.getByRole('list', { name: 'Europa' }))
    expect(europe.getAllByRole('checkbox').map(c => c.getAttribute('value'))).toEqual([
      'azores',
      'region-a',
      'region-b',
    ])
    expect(
      within(screen.getByRole('list', { name: 'Russland' })).getByRole('checkbox', { name: /Russland/ }),
    ).toBeEnabled()
    const large = within(screen.getByRole('list', { name: 'Große Zusammenstellungen' }))
    expect(large.getAllByRole('checkbox').map(c => c.getAttribute('value'))).toEqual(['alps', 'asia', 'europe'])
    expect(screen.getByText(/überschneiden sich mit Ländern/)).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: /San Marino/ })).not.toBeInTheDocument()
    // Sizes only where known.
    expect(screen.getByRole('checkbox', { name: /Region B/ }).closest('label')).toHaveTextContent('380 MB')
    expect(screen.getByRole('checkbox', { name: /Azoren/ }).closest('label')?.textContent).toBe('Azoren')
  })

  it('opens subdivisions below their country, one level at a time', async () => {
    renderDialog()
    await screen.findByRole('checkbox', { name: /Region B/ })
    expect(screen.queryByRole('checkbox', { name: /Region B North/ })).not.toBeInTheDocument()
    const toggle = screen.getByRole('button', { name: 'Teilregionen von Region B anzeigen' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('checkbox', { name: /Region B North/ })).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: /Region B Coast/ })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Teilregionen von Region B North anzeigen' }))
    await userEvent.click(screen.getByRole('checkbox', { name: /Region B Coast/ }))
    expect(screen.getByText('Ausgewählt: Region B Coast')).toBeInTheDocument()
  })

  it('searches all entries with their country as context and filters by continent', async () => {
    renderDialog()
    await screen.findByRole('checkbox', { name: /Region B/ })
    await userEvent.type(screen.getByLabelText('Region suchen'), 'coast')
    const hit = screen.getByRole('checkbox', { name: /Region B Coast/ })
    expect(hit.closest('label')).toHaveTextContent('Region B CoastRegion B')
    const regions = within(screen.getByRole('tabpanel', { name: 'Land wählen' }))
    expect(regions.getAllByRole('checkbox')).toHaveLength(1)
    await userEvent.clear(screen.getByLabelText('Region suchen'))
    await userEvent.selectOptions(screen.getByLabelText('Kontinent'), 'asia')
    expect(regions.getAllByRole('checkbox').map(c => c.getAttribute('value'))).toEqual(['region-c'])
    await userEvent.click(screen.getByRole('button', { name: 'Alle angezeigten auswählen' }))
    expect(screen.getByRole('checkbox', { name: /Region C/ })).toBeChecked()
  })

  it('starts from the server standard and applies the presets', async () => {
    renderDialog()
    await screen.findByRole('checkbox', { name: /Region B/ })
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
    // Without map data there is nothing to keep up to date.
    expect(screen.queryByRole('checkbox', { name: /^Automatisch aktuell halten/ })).not.toBeInTheDocument()
    expect(screen.getByText('Automatische Updates gibt es nur mit Kartendaten.')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Alles (Server-Standard)' }))
    expect(checkbox(/^Umgebungsdaten/)).toBeChecked()
    expect(checkbox(/^Automatisch aktuell halten/)).toBeChecked()
  })

  it('starts with the given regions selected and the given preset', async () => {
    renderDialog({ initialRegionIds: ['region-c'], initialPreset: 'analysis' })
    expect(screen.getByRole('tab', { name: 'Land wählen' })).toHaveAttribute('aria-selected', 'true')
    expect(await screen.findByRole('checkbox', { name: /Region C/ })).toBeChecked()
    expect(screen.getByText('Ausgewählt: Region C')).toBeInTheDocument()
    expect(checkbox(/^Kartendaten/)).toBeChecked()
    expect(checkbox(/^Höhendaten/)).toBeChecked()
    expect(checkbox(/^Routenplanung \(BRouter\)/)).not.toBeChecked()
    expect(checkbox(/^Automatisch aktuell halten/)).not.toBeChecked()
    await waitFor(
      () =>
        expect(mocks.plan).toHaveBeenLastCalledWith([
          {
            op: 'add',
            id: 'region-c',
            area: { kind: 'catalog', region_id: 'region-c', features: ['osm_data', 'elevation'], auto_update: false },
          },
        ]),
      PLAN_WAIT,
    )
  })

  it('adds the preset to the features of an area it edits', async () => {
    const area = makeArea({ id: 'region-c', label: 'Region C', features: ['routing_brouter'], auto_update: true })
    renderDialog({ mode: 'edit', area, initialPreset: 'analysis' })
    expect(checkbox(/^Kartendaten/)).toBeChecked()
    expect(checkbox(/^Höhendaten/)).toBeChecked()
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    // The area gains map data: it takes the preset's choice for automatic updates.
    expect(checkbox(/^Automatisch aktuell halten/)).not.toBeChecked()
    const save = screen.getByRole('button', { name: 'Speichern' })
    await waitFor(() => expect(save).toBeEnabled(), PLAN_WAIT)
    await userEvent.click(save)
    await waitFor(() =>
      expect(mocks.update).toHaveBeenCalledWith(
        'region-c',
        { features: ['osm_data', 'elevation', 'routing_brouter'], auto_update: false },
        false,
      ),
    )
  })

  it('adds requirements and locks a required feature while a dependent one is selected', async () => {
    renderDialog()
    await screen.findByRole('checkbox', { name: /Region B/ })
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
    await screen.findByRole('checkbox', { name: /Region B/ })
    expect(screen.queryByRole('checkbox', { name: /^Kartendaten/ })).not.toBeInTheDocument()
    expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
    expect(screen.getByRole('button', { name: 'Nur Auswertung' })).toBeDisabled()
  })

  it('shows the plan of the chosen region and adds the area', async () => {
    const { onClose } = renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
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
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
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
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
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

  it('keeps category choices and their open section when presets hide and show map data', async () => {
    renderDialog({ offered: ['osm_data', 'elevation', 'offline_map'] })
    await userEvent.click(screen.getByRole('button', { name: 'Erweitert: Kategorien' }))
    await userEvent.click(checkbox('Alle Kategorien'))
    await userEvent.click(checkbox('Gipfel'))
    const offline = screen.getByRole('button', { name: i18n.t('geodata.presets.offlineOnly') })
    await userEvent.click(offline)
    expect(screen.queryByRole('button', { name: 'Erweitert: Kategorien' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: i18n.t('geodata.presets.analysis') }))
    expect(screen.getByRole('button', { name: 'Erweitert: Kategorien' })).toHaveAttribute('aria-expanded', 'true')
    expect(checkbox('Gipfel')).not.toBeChecked()
    expect(screen.getByText('27 von 28 Kategorien')).toBeInTheDocument()
    expect(checkbox(i18n.t('geodata.dialog.autoUpdate'))).not.toBeChecked()
  })

  it('keeps a rectangle draft and input focus while options change and tabs switch', async () => {
    renderDialog({ initialBBox: SMALL_RECT })
    const name = screen.getByRole('textbox', { name: 'Name' })
    await userEvent.type(name, 'Region draft')
    expect(name).toHaveFocus()
    expect(screen.getByRole('textbox', { name: 'Name' })).toBe(name)
    const picker = screen.getByTestId('bbox-picker')
    await userEvent.click(screen.getByRole('button', { name: i18n.t('geodata.presets.analysis') }))
    expect(screen.getByTestId('bbox-picker')).toBe(picker)
    expect(name).toHaveValue('Region draft')
    await userEvent.click(screen.getByRole('tab', { name: 'Land wählen' }))
    await userEvent.click(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' }))
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('Region draft')
    expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-value', JSON.stringify(SMALL_RECT))
  })

  it('cancels a changed draft without submitting or planning its removal', async () => {
    const { onClose } = renderDialog({ initialBBox: SMALL_RECT, initialRectLabel: 'Draft area' })
    await userEvent.click(screen.getByRole('button', { name: i18n.t('geodata.presets.analysis') }))
    await userEvent.click(screen.getByRole('button', { name: i18n.t('common.cancel') }))
    expect(onClose).toHaveBeenCalledOnce()
    expect(mocks.create).not.toHaveBeenCalled()
    expect(mocks.update).not.toHaveBeenCalled()
    expect(mocks.planChange).not.toHaveBeenCalled()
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
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    await screen.findByText(/Download 380 MB/, undefined, PLAN_WAIT)
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled())
    await userEvent.click(add)
    const dialog = screen.getAllByRole('dialog')[0]
    expect(
      await within(dialog).findByText('Region B konnte nicht hinzugefügt werden: Dieses Gebiet gibt es bereits.'),
    ).toBeInTheDocument()
  })

  it('adds a region for a trip and plans its removal after the same confirmation as a removal', async () => {
    const { onClose } = renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    expect(screen.queryByLabelText('Entfernen am')).not.toBeInTheDocument()
    await userEvent.click(checkbox('Später wieder entfernen'))
    fireEvent.change(screen.getByLabelText('Entfernen am'), { target: { value: '2099-07-15' } })
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
    await userEvent.click(add)
    expect(screen.getByRole('heading', { name: 'Region B am 15.07.2099 entfernen?' })).toBeInTheDocument()
    expect(mocks.create).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Hinzufügen und Entfernen am 15.07.2099 planen' }))
    await waitFor(() => expect(mocks.planChange).toHaveBeenCalledWith('region-b', { date: '2099-07-15', delete: true }))
    expect(mocks.create).toHaveBeenCalledTimes(1)
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'success', message: 'Das Entfernen am 15.07.2099 ist geplant.' }),
    )
    expect(onClose).toHaveBeenCalled()
  })

  it('keeps an added area and says so when its removal cannot be planned', async () => {
    mocks.planChange.mockRejectedValue(new Error('offline'))
    const { onClose } = renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    await userEvent.click(checkbox('Später wieder entfernen'))
    fireEvent.change(screen.getByLabelText('Entfernen am'), { target: { value: '2099-07-15' } })
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
    await userEvent.click(add)
    await userEvent.click(screen.getByRole('button', { name: 'Hinzufügen und Entfernen am 15.07.2099 planen' }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'warning',
        title: 'Region B wurde hinzugefügt, das Entfernen aber nicht geplant',
        duration: 0,
      }),
    )
    // The success toast does not claim the removal is planned.
    const success = mocks.addToast.mock.calls.map(c => c[0]).find(toast => toast.type === 'success')
    expect(success).toBeDefined()
    expect(success?.message).toBeUndefined()
  })

  it('colours every checkbox with the chosen accent', async () => {
    renderDialog()
    await screen.findByRole('checkbox', { name: /Region B/ })
    await userEvent.click(checkbox('Später wieder entfernen'))
    for (const box of screen.getAllByRole('checkbox')) expect(box).toHaveClass('accent-accent-DEFAULT')
  })

  it('starts the later removal on the earliest day in the zone of the tasks once it is known', async () => {
    // 23:30 in New York is already the next day in Berlin.
    const now = new Date('2099-07-15T03:30:00Z')
    const onClose = vi.fn()
    const props = {
      mode: 'add' as const,
      areas: [],
      offered: ALL,
      defaults: { features: ['osm_data' as const], auto_update: true },
      allCategories: ALL_CATEGORIES,
      now,
      onClose,
    }
    const { rerender } = render(<AreaDialog {...props} timeZone={null} />, { wrapper })
    await screen.findByRole('checkbox', { name: /Region B/ })
    rerender(<AreaDialog {...props} timeZone="Europe/Berlin" />)
    await userEvent.click(checkbox('Später wieder entfernen'))
    expect(screen.getByLabelText('Entfernen am')).toHaveValue('2099-07-16')
    rerender(<AreaDialog {...props} timeZone="America/New_York" />)
    expect(screen.getByLabelText('Entfernen am')).toHaveValue('2099-07-15')
  })

  it('does not offer a later removal while the zone of the tasks is unknown', async () => {
    renderDialog({ timeZone: null })
    await screen.findByRole('checkbox', { name: /Region B/ })
    expect(screen.queryByRole('checkbox', { name: 'Später wieder entfernen' })).not.toBeInTheDocument()
  })

  it('blocks adding with a removal day that has begun already', async () => {
    renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    await userEvent.click(checkbox('Später wieder entfernen'))
    fireEvent.change(screen.getByLabelText('Entfernen am'), { target: { value: '2000-01-01' } })
    expect(screen.getByText(/^Wähle einen Tag ab /)).toBeInTheDocument()
    await new Promise(r => setTimeout(r, 700))
    expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeDisabled()
  })

  it('adds several regions with one combined preview, one request per region', async () => {
    mocks.create.mockImplementation(async (req: { region_id: string }) => makeArea({ id: req.region_id }))
    const { onClose } = renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: /Region C/ }))
    expect(screen.getByText('Ausgewählt: Region B und Region C')).toBeInTheDocument()
    await waitFor(() => expect(mocks.plan).toHaveBeenCalled(), PLAN_WAIT)
    const lastPlan = mocks.plan.mock.calls.at(-1)?.[0] as { op: string; id: string }[]
    expect(lastPlan.map(c => [c.op, c.id])).toEqual([
      ['add', 'region-b'],
      ['add', 'region-c'],
    ])
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled())
    await userEvent.click(add)
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.create.mock.calls.map(c => c[0].region_id)).toEqual(['region-b', 'region-c'])
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ title: '2 Gebiete hinzugefügt; sie werden im Hintergrund angewendet.' }),
    )
  })

  it('stops at the first refused region and keeps only the regions not added', async () => {
    const { ApiError } = await import('@/api/client')
    mocks.create.mockImplementation(async (req: { region_id: string }) => {
      if (req.region_id === 'region-c') throw new ApiError(409, '', { error: 'area_exists' })
      return makeArea({ id: req.region_id })
    })
    const { onClose } = renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: /Region C/ }))
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
    await userEvent.click(add)
    expect(
      await screen.findByText(
        'Bereits hinzugefügt: Region B. Region C konnte nicht hinzugefügt werden: Dieses Gebiet gibt es bereits.',
      ),
    ).toBeInTheDocument()
    expect(mocks.create).toHaveBeenCalledTimes(2)
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole('checkbox', { name: /Region B/ })).not.toBeChecked()
    expect(screen.getByRole('checkbox', { name: /Region C/ })).toBeChecked()
  })

  it('sends "all categories" when every category is ticked again', async () => {
    renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Erweitert: Kategorien' }))
    await userEvent.click(checkbox('Alle Kategorien'))
    await userEvent.click(checkbox('Gipfel'))
    await userEvent.click(checkbox('Gipfel'))
    expect(screen.queryByText(/von 28 Kategorien/)).not.toBeInTheDocument()
    const add = screen.getByRole('button', { name: 'Hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
    await userEvent.click(add)
    await waitFor(() => expect(mocks.create).toHaveBeenCalled())
    expect(mocks.create.mock.calls[0][0]).not.toHaveProperty('categories')
  })

  it('treats a stored full category list as all categories', async () => {
    renderDialog({ mode: 'edit', area: makeArea({ categories: [...ALL_CATEGORIES] }) })
    await userEvent.click(screen.getByRole('button', { name: 'Erweitert: Kategorien' }))
    expect(screen.queryByText(/von 28 Kategorien/)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('names why the server refuses a change and blocks submitting it', async () => {
    const { ApiError } = await import('@/api/client')
    mocks.plan.mockRejectedValue(new ApiError(422, '', { error: 'feature_not_offered' }))
    renderDialog()
    await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
    expect(
      await screen.findByText(
        'So nicht möglich: Eine gewählte Funktion bietet dieser Server nicht an.',
        undefined,
        PLAN_WAIT,
      ),
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeDisabled()
  })

  it('keeps submitting possible while the area is busy for a moment', async () => {
    const { ApiError } = await import('@/api/client')
    mocks.plan.mockRejectedValue(new ApiError(409, '', { error: 'area_working' }))
    renderDialog({ mode: 'edit', area: makeArea() })
    await userEvent.click(checkbox(/^Umgebungsdaten/))
    expect(
      await screen.findByText(/So nicht möglich: Das Gebiet wird gerade angewendet/, undefined, PLAN_WAIT),
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
  })

  describe('tabs', () => {
    function renderAdd() {
      render(
        <AreaDialog
          mode="add"
          areas={[]}
          offered={ALL}
          defaults={{ features: ['osm_data', 'elevation'], auto_update: true }}
          allCategories={ALL_CATEGORIES}
          onClose={vi.fn()}
        />,
        { wrapper },
      )
    }

    it('follows the tabs pattern: roving tabindex, arrows, Home and End move selection and focus', async () => {
      renderAdd()
      const catalog = screen.getByRole('tab', { name: 'Land wählen' })
      const rect = screen.getByRole('tab', { name: 'Ausschnitt zeichnen' })
      expect(catalog).toHaveAttribute('tabindex', '0')
      expect(rect).toHaveAttribute('tabindex', '-1')
      expect(catalog).toHaveAttribute('aria-controls')

      catalog.focus()
      await userEvent.keyboard('{ArrowRight}')
      expect(rect).toHaveAttribute('aria-selected', 'true')
      expect(rect).toHaveFocus()
      expect(rect).toHaveAttribute('tabindex', '0')
      expect(catalog).toHaveAttribute('tabindex', '-1')

      await userEvent.keyboard('{ArrowRight}')
      expect(catalog).toHaveAttribute('aria-selected', 'true')
      expect(catalog).toHaveFocus()

      await userEvent.keyboard('{ArrowLeft}')
      expect(rect).toHaveFocus()
      await userEvent.keyboard('{Home}')
      expect(catalog).toHaveFocus()
      expect(catalog).toHaveAttribute('aria-selected', 'true')
      await userEvent.keyboard('{End}')
      expect(rect).toHaveFocus()
      expect(rect).toHaveAttribute('aria-selected', 'true')
    })
  })

  describe('rectangle', () => {
    async function openRectangleTab(areas: GeoArea[] = []) {
      render(
        <AreaDialog
          mode="add"
          areas={areas}
          offered={ALL}
          defaults={{ features: ['osm_data', 'elevation'], auto_update: true }}
          allCategories={ALL_CATEGORIES}
          onClose={vi.fn()}
        />,
        { wrapper },
      )
      await userEvent.click(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' }))
      expect(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' })).toHaveAttribute('aria-selected', 'true')
    }

    it('plans and adds a named rectangle with the outlines of existing areas', async () => {
      mocks.create.mockImplementation(async () => makeArea({ id: 'area-0a1b2c3d', kind: 'bbox', label: 'Gardasee' }))
      await openRectangleTab([makeArea({ id: 'region-a', label: 'Region A' })])
      const picker = screen.getByTestId('bbox-picker')
      await waitFor(() => expect(picker).toHaveAttribute('data-max', '4'))
      expect(picker).toHaveAttribute('data-areas', 'Region A')
      expect(screen.getByText('Der Name ist für alle Nutzer dieses Servers sichtbar.')).toBeInTheDocument()
      expect(screen.getByText('Zeichne einen Ausschnitt und gib ihm einen Namen.')).toBeInTheDocument()

      await userEvent.click(screen.getByRole('button', { name: 'draw small' }))
      const add = screen.getByRole('button', { name: 'Hinzufügen' })
      expect(add).toBeDisabled()
      expect(mocks.plan).not.toHaveBeenCalled()

      await userEvent.type(screen.getByLabelText('Name'), '  Gardasee ')
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      expect(mocks.plan).toHaveBeenLastCalledWith([
        {
          op: 'add',
          area: {
            kind: 'bbox',
            label: 'Gardasee',
            bbox: SMALL_RECT,
            features: ['osm_data', 'elevation'],
            auto_update: true,
          },
        },
      ])
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual({
        kind: 'bbox',
        label: 'Gardasee',
        bbox: SMALL_RECT,
        features: ['osm_data', 'elevation'],
        auto_update: true,
      })
    })

    it('opens on the rectangle tab with a prefilled rectangle and adds it under a name', async () => {
      const prefill = { min_lon: 10, min_lat: 46, max_lon: 12, max_lat: 47 }
      mocks.create.mockImplementation(async () => makeArea({ id: 'area-0a1b2c3d', kind: 'bbox', label: 'Alt' }))
      renderDialog({ initialBBox: prefill })
      expect(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' })).toHaveAttribute('aria-selected', 'true')
      const picker = screen.getByTestId('bbox-picker')
      expect(picker).toHaveAttribute('data-value', JSON.stringify(prefill))
      expect(screen.queryByRole('note')).not.toBeInTheDocument()
      await waitFor(() => expect(picker).toHaveAttribute('data-max', '4'))
      await userEvent.type(screen.getByLabelText('Name'), 'Alt')
      const add = screen.getByRole('button', { name: 'Hinzufügen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual(
        expect.objectContaining({ kind: 'bbox', label: 'Alt', bbox: prefill }),
      )
    })

    it.each(['name', 'bounds'])('stops previewing and saving when valid rectangle %s become invalid', async field => {
      renderDialog({ initialBBox: SMALL_RECT, initialRectLabel: 'Draft area' })
      const add = screen.getByRole('button', { name: 'Hinzufügen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      const planned = mocks.plan.mock.calls.length
      if (field === 'name') {
        fireEvent.change(screen.getByLabelText('Name'), { target: { value: '   ' } })
      } else {
        await userEvent.click(screen.getByRole('button', { name: 'draw large' }))
      }
      expect(add).toBeDisabled()
      await new Promise(resolve => setTimeout(resolve, 700))
      expect(mocks.plan).toHaveBeenCalledTimes(planned)
      await userEvent.click(add)
      expect(mocks.create).not.toHaveBeenCalled()
    })

    it('says when the prefilled rectangle was cut to the size limit', () => {
      renderDialog({ initialBBox: SMALL_RECT, initialBBoxClamped: true })
      expect(screen.getByRole('note')).toHaveTextContent('Der Ausschnitt ist auf die erlaubte Größe verkleinert')
    })

    it('drops the cut note once another rectangle is drawn', async () => {
      renderDialog({ initialBBox: SMALL_RECT, initialBBoxClamped: true })
      expect(screen.getByRole('note')).toBeInTheDocument()
      await userEvent.click(screen.getByRole('button', { name: 'draw large' }))
      expect(screen.queryByRole('note')).not.toBeInTheDocument()
    })

    it('names the activities when a rectangle around them was cut, and starts with the given name', () => {
      renderDialog({
        initialBBox: SMALL_RECT,
        initialBBoxClamped: true,
        initialBBoxOrigin: 'activities',
        initialRectLabel: 'Region C (Ausschnitt)',
      })
      expect(screen.getByRole('note')).toHaveTextContent(/^Deine Aktivitäten liegen weiter verteilt/)
      expect(screen.getByLabelText('Name')).toHaveValue('Region C (Ausschnitt)')
    })

    it('names a link as the origin of a cut rectangle', () => {
      renderDialog({ initialBBox: SMALL_RECT, initialBBoxClamped: true, initialBBoxOrigin: 'link' })
      expect(screen.getByRole('note')).toHaveTextContent(/^Der vorgeschlagene Ausschnitt ist größer/)
    })

    it('shows the warnings of a created rectangle', async () => {
      mocks.addToast.mockClear()
      mocks.create.mockImplementation(async () => ({
        ...makeArea({ id: 'area-0a1b2c3d', kind: 'bbox', label: 'Gardasee' }),
        warnings: [{ code: 'source_missing', params: { area: 'area-0a1b2c3d', source: 'region-c' } }],
      }))
      await openRectangleTab()
      await userEvent.click(screen.getByRole('button', { name: 'draw small' }))
      await userEvent.type(screen.getByLabelText('Name'), 'Gardasee')
      const add = screen.getByRole('button', { name: 'Hinzufügen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      await waitFor(() =>
        expect(mocks.addToast).toHaveBeenCalledWith(
          expect.objectContaining({ type: 'warning', message: expect.stringContaining('Gardasee: Die Region') }),
        ),
      )
    })

    it('does not plan a rectangle larger than the server allows', async () => {
      await openRectangleTab()
      await waitFor(() => expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-max', '4'))
      await userEvent.type(screen.getByLabelText('Name'), 'Groß')
      await userEvent.click(screen.getByRole('button', { name: 'draw large' }))
      expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeDisabled()
      await new Promise(r => setTimeout(r, 700))
      expect(mocks.plan).not.toHaveBeenCalled()
    })

    it('names the rule of a rectangle the server refuses, and a rectangle without source', async () => {
      const { ApiError } = await import('@/api/client')
      mocks.settings.mockResolvedValue({})
      mocks.plan.mockRejectedValueOnce(
        new ApiError(422, '', { error: 'bbox_invalid', details: { rule: 'area', max_sq_deg: 2 } }),
      )
      await openRectangleTab()
      await userEvent.type(screen.getByLabelText('Name'), 'Groß')
      await userEvent.click(screen.getByRole('button', { name: 'draw large' }))
      expect(
        await screen.findByText(
          'So nicht möglich: Der Ausschnitt ist 6 Quadratgrad groß, erlaubt sind höchstens 2.',
          undefined,
          PLAN_WAIT,
        ),
      ).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeDisabled()

      mocks.plan.mockRejectedValueOnce(new ApiError(422, '', { error: 'no_source' }))
      await userEvent.click(screen.getByRole('button', { name: 'draw small' }))
      expect(
        await screen.findByText(/Für diesen Ausschnitt gibt es keine Kartendatei/, undefined, PLAN_WAIT),
      ).toBeInTheDocument()
    })

    it('keeps the region choice when switching tabs', async () => {
      renderDialog()
      await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
      await userEvent.click(screen.getByRole('tab', { name: 'Ausschnitt zeichnen' }))
      expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeDisabled()
      await userEvent.click(screen.getByRole('tab', { name: 'Land wählen' }))
      expect(screen.getByRole('checkbox', { name: /Region B/ })).toBeChecked()
    })
  })
  describe('approving a request', () => {
    const REQUEST: AreaDialogRequest = {
      id: 'req-1',
      features: ['osm_data', 'routing_badrouter'],
      requester: 'Alex Example',
      note: 'For my tours',
    }

    it('fixes the requested region, shows who asked and starts with the requested functions', async () => {
      renderDialog({ request: REQUEST, initialTab: 'catalog', initialRegionIds: ['region-b'] })
      expect(screen.getByRole('heading', { name: 'Anfrage annehmen' })).toBeInTheDocument()
      expect(screen.getByText('Anfrage von Alex Example')).toBeInTheDocument()
      expect(screen.getByText('Notiz: For my tours')).toBeInTheDocument()
      // The region is not chosen again.
      expect(screen.queryByRole('tablist')).not.toBeInTheDocument()
      expect(screen.queryByRole('checkbox', { name: /Region B/ })).not.toBeInTheDocument()
      expect(await screen.findByText('Angefragte Region: Region B')).toBeInTheDocument()
      // The functions asked for, with what BadRouter routing requires.
      expect(checkbox(/^Routenplanung mit Vorschlägen/)).toBeChecked()
      expect(checkbox(/^Kartendaten/)).toBeChecked()
      expect(checkbox(/^Höhendaten/)).toBeChecked()
      expect(checkbox(/^Routenplanung \(BRouter\)/)).not.toBeChecked()
    })

    it('creates the area with the request id and says the request is accepted', async () => {
      const { onClose } = renderDialog({ request: REQUEST, initialTab: 'catalog', initialRegionIds: ['region-b'] })
      const add = screen.getByRole('button', { name: 'Gebiet anlegen und Anfrage annehmen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      // The plan never carries the request id.
      expect(JSON.stringify(mocks.plan.mock.calls)).not.toContain('request_id')
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual(
        expect.objectContaining({ kind: 'catalog', region_id: 'region-b', request_id: 'req-1' }),
      )
      await waitFor(() => expect(onClose).toHaveBeenCalled())
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'success', title: 'Gebiet angelegt, Anfrage angenommen' }),
      )
    })

    it('adds a requested rectangle under the name the admin gives it', async () => {
      mocks.create.mockImplementation(async () => makeArea({ id: 'area-0a1b2c3d', kind: 'bbox', label: 'Gardasee' }))
      renderDialog({ request: REQUEST, initialTab: 'bbox', initialBBox: SMALL_RECT, initialBBoxOrigin: 'request' })
      expect(screen.queryByRole('tablist')).not.toBeInTheDocument()
      expect(screen.getByTestId('bbox-picker')).toHaveAttribute('data-value', JSON.stringify(SMALL_RECT))
      const add = screen.getByRole('button', { name: 'Gebiet anlegen und Anfrage annehmen' })
      expect(add).toBeDisabled()
      await userEvent.type(screen.getByLabelText('Name'), 'Gardasee')
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual(
        expect.objectContaining({ kind: 'bbox', label: 'Gardasee', bbox: SMALL_RECT, request_id: 'req-1' }),
      )
    })

    it('says a requested rectangle was cut to the size limit', () => {
      renderDialog({
        request: REQUEST,
        initialTab: 'bbox',
        initialBBox: SMALL_RECT,
        initialBBoxClamped: true,
        initialBBoxOrigin: 'request',
      })
      expect(screen.getByRole('note')).toHaveTextContent('Der angefragte Ausschnitt ist größer')
    })

    it('closes with a warning and creates nothing when the request was decided meanwhile', async () => {
      const { ApiError } = await import('@/api/client')
      mocks.create.mockRejectedValue(new ApiError(409, '', { error: 'request_not_pending' }))
      const { onClose } = renderDialog({ request: REQUEST, initialTab: 'catalog', initialRegionIds: ['region-b'] })
      const add = screen.getByRole('button', { name: 'Gebiet anlegen und Anfrage annehmen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      await waitFor(() => expect(onClose).toHaveBeenCalled())
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'warning',
          title: 'Die Anfrage wurde inzwischen entschieden oder zurückgezogen. Es wurde kein Gebiet angelegt.',
        }),
      )
      expect(mocks.addToast).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
    })

    it('sends the note to the requester with the approval', async () => {
      renderDialog({ request: REQUEST, initialTab: 'catalog', initialRegionIds: ['region-b'] })
      await userEvent.type(screen.getByLabelText('Hinweis für Alex Example (optional)'), '  Ready next week  ')
      const add = screen.getByRole('button', { name: 'Gebiet anlegen und Anfrage annehmen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual(
        expect.objectContaining({ request_id: 'req-1', request_note: 'Ready next week' }),
      )
    })

    it('names requested functions this server does not offer', () => {
      renderDialog({
        request: REQUEST,
        initialTab: 'catalog',
        initialRegionIds: ['region-b'],
        offered: ['osm_data', 'elevation', 'routing_brouter', 'coverage'],
      })
      expect(screen.getByText(/^Nicht angeboten: Routenplanung mit Vorschlägen/)).toBeInTheDocument()
    })

    it('keeps the dialog open when the requested region has an area already', async () => {
      const { ApiError } = await import('@/api/client')
      mocks.create.mockRejectedValue(new ApiError(409, '', { error: 'area_exists' }))
      const { onClose } = renderDialog({ request: REQUEST, initialTab: 'catalog', initialRegionIds: ['region-b'] })
      const add = screen.getByRole('button', { name: 'Gebiet anlegen und Anfrage annehmen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      expect(await screen.findByRole('alert')).toHaveTextContent('Dieses Gebiet gibt es bereits.')
      expect(onClose).not.toHaveBeenCalled()
    })
  })

  describe('approving a request for a region that is an area already', () => {
    const REQUEST: AreaDialogRequest = {
      id: 'req-2',
      features: ['coverage'],
      requester: 'Alex Example',
      note: '',
    }

    it('adds the requested functions to the area and links the request after the save', async () => {
      const area = makeArea()
      const { onClose } = renderDialog({ mode: 'edit', area, request: REQUEST })
      expect(screen.getByRole('heading', { name: 'Anfrage annehmen' })).toBeInTheDocument()
      expect(screen.getByText(/Die Region ist schon das Gebiet „Region A“/)).toBeInTheDocument()
      // The area's functions stay, the requested one is added.
      expect(checkbox(/^Umgebungsdaten/)).toBeChecked()
      expect(checkbox(/^Kartendaten/)).toBeChecked()
      expect(checkbox(/^Routenplanung \(BRouter\)/)).toBeChecked()
      await userEvent.type(screen.getByLabelText('Hinweis für Alex Example (optional)'), 'Added')
      const save = screen.getByRole('button', { name: 'Speichern und Anfrage annehmen' })
      await waitFor(() => expect(save).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(save)
      await waitFor(() => expect(mocks.approve).toHaveBeenCalledWith('req-2', 'region-a', 'Added'))
      expect(mocks.update).toHaveBeenCalledWith(
        'region-a',
        expect.objectContaining({ features: expect.arrayContaining(['coverage', 'osm_data']) }),
        false,
      )
      expect(mocks.update.mock.invocationCallOrder[0]).toBeLessThan(mocks.approve.mock.invocationCallOrder[0])
      await waitFor(() => expect(onClose).toHaveBeenCalled())
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'success', title: 'Gebiet gespeichert, Anfrage angenommen' }),
      )
    })

    it('only links the request when the area has the functions already', async () => {
      renderDialog({ mode: 'edit', area: makeArea(), request: { ...REQUEST, features: ['elevation'] } })
      const save = screen.getByRole('button', { name: 'Speichern und Anfrage annehmen' })
      await waitFor(() => expect(save).toBeEnabled())
      await userEvent.click(save)
      await waitFor(() => expect(mocks.approve).toHaveBeenCalledWith('req-2', 'region-a', undefined))
      expect(mocks.update).not.toHaveBeenCalled()
    })

    it('keeps the saved area and says so when the request was decided meanwhile', async () => {
      const { ApiError } = await import('@/api/client')
      mocks.approve.mockRejectedValue(new ApiError(409, '', { error: 'request_not_pending' }))
      const { onClose } = renderDialog({ mode: 'edit', area: makeArea(), request: REQUEST })
      const save = screen.getByRole('button', { name: 'Speichern und Anfrage annehmen' })
      await waitFor(() => expect(save).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(save)
      await waitFor(() => expect(onClose).toHaveBeenCalled())
      expect(mocks.update).toHaveBeenCalledTimes(1)
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'warning',
          title:
            'Das Gebiet ist gespeichert. Die Anfrage wurde inzwischen entschieden oder zurückgezogen und ist nicht verknüpft.',
        }),
      )
    })
  })

  describe('offline map', () => {
    const WITH_OFFLINE: GeoFeature[] = [...ALL, 'offline_map']

    function offlinePlan(offline: Partial<GeoPlanOffline>, warnings: GeoPlan['warnings'] = []): GeoPlan {
      return makePlan({
        areas: [
          {
            id: 'region-b',
            steps: [],
            seconds: 0,
            basis: 'measured',
            offline: {
              max_zoom: 13,
              bytes: 1_800_000_000,
              by_zoom: {
                '10': 20_000_000,
                '11': 60_000_000,
                '12': 400_000_000,
                '13': 1_800_000_000,
                '14': 5_000_000_000,
                '15': 14_000_000_000,
              },
              cells: 4,
              local_cells: 1,
              download_bytes: 1_200_000_000,
              seconds: 240,
              build: '20261207',
              basis: 'measured',
              ...offline,
            },
          },
        ],
        warnings,
      })
    }

    async function selectOnlyOffline() {
      await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
      await userEvent.click(screen.getByRole('button', { name: 'Nur Offline-Karte' }))
    }

    it('offers the preset Nur Offline-Karte only where the server offers the feature', async () => {
      renderDialog()
      expect(screen.getByRole('button', { name: 'Nur Offline-Karte' })).toBeDisabled()
    })

    it('selects only the offline map with the preset and shows the detail level with its default', async () => {
      mocks.plan.mockImplementation(async () => offlinePlan({}))
      renderDialog({ offered: WITH_OFFLINE })
      await selectOnlyOffline()
      expect(checkbox(/^Offline-Karte/)).toBeChecked()
      expect(checkbox(/^Kartendaten/)).not.toBeChecked()
      const detail = screen.getByLabelText('Detailstufe')
      expect(detail).toHaveValue('13')
      expect(
        within(detail)
          .getAllByRole('option')
          .map(o => o.getAttribute('value')),
      ).toEqual(['10', '11', '12', '13', '14', '15'])
    })

    it('shows the size of each detail level from the preview and the offline line', async () => {
      mocks.plan.mockImplementation(async () => offlinePlan({}))
      renderDialog({ offered: WITH_OFFLINE })
      await selectOnlyOffline()
      const option = await screen.findByRole('option', { name: /^Stufe 13 · 1,7 GB$/ }, PLAN_WAIT)
      expect(option).toBeInTheDocument()
      expect(screen.getByRole('option', { name: /^Stufe 15 · 13 GB$/ })).toBeInTheDocument()
      expect(
        screen.getByText('Offline-Karte: 4 Zellen · davon 1 lokal · Download 1,1 GB · aus Stand 07.12.2026'),
      ).toBeInTheDocument()
      // A map-only add has no steps and is still work.
      expect(screen.queryByText('Keine Arbeit nötig.')).not.toBeInTheDocument()
    })

    it('sends the chosen detail level with the add, together with the request id and the note', async () => {
      mocks.plan.mockImplementation(async () => offlinePlan({}))
      renderDialog({
        offered: WITH_OFFLINE,
        request: { id: 'req-9', features: ['offline_map'], requester: 'Alex Example', note: '' },
        initialTab: 'catalog',
        initialRegionIds: ['region-b'],
      })
      expect(checkbox(/^Offline-Karte/)).toBeChecked()
      await userEvent.selectOptions(screen.getByLabelText('Detailstufe'), '14')
      await userEvent.type(screen.getByLabelText('Hinweis für Alex Example (optional)'), 'Done')
      const add = screen.getByRole('button', { name: 'Gebiet anlegen und Anfrage annehmen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual(
        expect.objectContaining({
          kind: 'catalog',
          region_id: 'region-b',
          offline_detail: 14,
          request_id: 'req-9',
          request_note: 'Done',
        }),
      )
      expect(mocks.create.mock.calls[0][0]).not.toHaveProperty('confirm_legacy_replace')
    })

    it('sends no detail level without the offline map', async () => {
      renderDialog({ offered: WITH_OFFLINE })
      await userEvent.click(await screen.findByRole('checkbox', { name: /Region B/ }))
      expect(screen.queryByLabelText('Detailstufe')).not.toBeInTheDocument()
      const add = screen.getByRole('button', { name: 'Hinzufügen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).not.toHaveProperty('offline_detail')
    })

    it('asks to confirm the replacement of the manually placed archive and sends the confirmation', async () => {
      const legacy = {
        code: 'offline_legacy_archive',
        params: {
          area: 'region-b',
          path: 'data/tiles/basemap.pmtiles',
          bytes: 106_430_464,
          modified_at: '2026-11-02T10:00:00Z',
        },
      }
      mocks.plan.mockImplementation(async () => offlinePlan({}, [legacy]))
      renderDialog({ offered: WITH_OFFLINE })
      await selectOnlyOffline()
      expect(
        await screen.findByText(
          /von Hand abgelegte Offline-Karte \(data\/tiles\/basemap.pmtiles, 101,5 MB, vom 02.11.2026\)/,
          undefined,
          PLAN_WAIT,
        ),
      ).toBeInTheDocument()
      const confirm = screen.getByRole('checkbox', {
        name: 'Die verwaltete Offline-Karte ersetzt die von Hand abgelegte Datei. Außerhalb der Gebiete mit Offline-Karte bleiben danach nur grobe Übersichtskacheln.',
      })
      const add = screen.getByRole('button', { name: 'Hinzufügen' })
      expect(confirm).not.toBeChecked()
      expect(add).toBeDisabled()
      await userEvent.click(confirm)
      await waitFor(() => expect(add).toBeEnabled())
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual(
        expect.objectContaining({ offline_detail: 13, confirm_legacy_replace: true }),
      )
    })

    it('shows the confirmation after the server asks for it', async () => {
      const { ApiError } = await import('@/api/client')
      mocks.plan.mockImplementation(async () => offlinePlan({}))
      mocks.create.mockRejectedValueOnce(new ApiError(422, '', { error: 'offline_legacy_confirm_required' }))
      renderDialog({ offered: WITH_OFFLINE })
      await selectOnlyOffline()
      const add = screen.getByRole('button', { name: 'Hinzufügen' })
      await waitFor(() => expect(add).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(add)
      expect(await screen.findByRole('alert')).toHaveTextContent('Bestätige zuerst')
      expect(screen.getByRole('checkbox', { name: /ersetzt die von Hand abgelegte Datei/ })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeDisabled()
    })

    it('blocks saving and disables the confirmation while no worker can build the offline map', async () => {
      const legacy = {
        code: 'offline_legacy_archive',
        params: { area: 'region-b', path: 'basemap.pmtiles', bytes: 1024, modified_at: '2026-11-02T10:00:00Z' },
      }
      const unavailable = { code: 'offline_unavailable', params: { area: 'region-b', reason: 'no_worker' } }
      mocks.plan.mockImplementation(async () => offlinePlan({}, [unavailable, legacy]))
      renderDialog({ offered: WITH_OFFLINE })
      await selectOnlyOffline()
      // Once in the warning list, once next to the disabled confirmation.
      expect(
        await screen.findAllByText(
          /Keine laufende Instanz hat das Verzeichnis der Offline-Karte eingebunden/,
          undefined,
          PLAN_WAIT,
        ),
      ).toHaveLength(2)
      expect(screen.getByRole('checkbox', { name: /ersetzt die von Hand abgelegte Datei/ })).toBeDisabled()
      expect(
        screen.getByText(
          'Erst möglich, wenn die Offline-Karte gebaut werden kann. Keine laufende Instanz hat das Verzeichnis der Offline-Karte eingebunden.',
        ),
      ).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeDisabled()
    })

    it('shows the seams of neighbouring cells as a hint that does not block saving', async () => {
      const seams = {
        code: 'offline_seams',
        params: { area: 'region-b', build_date: '20261207', neighbour_dates: ['20261130', '20261101'] },
      }
      mocks.plan.mockImplementation(async () => offlinePlan({}, [seams]))
      renderDialog({ offered: WITH_OFFLINE })
      await selectOnlyOffline()
      expect(
        await screen.findByText(
          'Region B: Nachbarzellen bleiben bis zur nächsten Aktualisierung auf Stand 30.11.2026 und 01.11.2026; an Zellgrenzen können Straßen versetzt sein.',
          undefined,
          PLAN_WAIT,
        ),
      ).toBeInTheDocument()
      await waitFor(() => expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeEnabled())
    })

    it('changes only the detail level of an area that has the offline map', async () => {
      const area = makeArea({
        features: ['offline_map'],
        offline_detail: 13,
        features_status: {},
        osm: { has_data: false, source_timestamp: null, generation: 0, last_import_failed: false },
      })
      mocks.plan.mockImplementation(async () => offlinePlan({ cells: 4 }))
      renderDialog({ mode: 'edit', area, offered: WITH_OFFLINE })
      const detail = screen.getByLabelText('Detailstufe')
      expect(detail).toHaveValue('13')
      // The sizes are known before anything changes.
      expect(await screen.findByRole('option', { name: /^Stufe 14 · 4,7 GB$/ }, PLAN_WAIT)).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
      await userEvent.selectOptions(detail, '14')
      const save = screen.getByRole('button', { name: 'Speichern' })
      await waitFor(() => expect(save).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(save)
      await waitFor(() => expect(mocks.update).toHaveBeenCalledWith('region-a', { offline_detail: 14 }, false))
    })

    it('keeps an independent offline edit available and names the installed file date', async () => {
      const plan = offlinePlan({})
      plan.areas[0].sources = [
        { id: 'region-a', label: 'Region A', state: 'present', source_timestamp: '2025-01-02T12:00:00Z' },
      ]
      mocks.plan.mockResolvedValue(plan)
      renderDialog({ mode: 'edit', area: makeArea(), offered: WITH_OFFLINE })
      await userEvent.click(checkbox(/^Offline-Karte/))
      expect(
        await screen.findByText(/lokaler Stand 02.01.2025 · bleibt unverändert/, {}, PLAN_WAIT),
      ).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
    })

    it('requires a separate decision for an unapproved full download on a pending refresh', async () => {
      const plan = makePlan({
        warnings: [
          { code: 'redownload_needed', params: { area: 'region-a', source: 'region-a', download_bytes: 1024 } },
        ],
      })
      mocks.plan.mockResolvedValue(plan)
      renderDialog({ mode: 'edit', area: makeArea(), offered: WITH_OFFLINE })
      await userEvent.click(checkbox(/^Höhendaten/))
      expect(
        await screen.findByText(/ausstehende Update braucht einen vollständigen Download/, {}, PLAN_WAIT),
      ).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
      expect(mocks.update).not.toHaveBeenCalled()
    })

    it.each([
      makeArea({ state: 'attention', last_error: { code: 'timeout' } }),
      makeArea({ state: 'pending', osm: { ...makeArea().osm, generation: 0 } }),
    ])('offers the update through the menu when the primary button is unavailable for $state', async area => {
      const onAction = vi.fn()
      const update = areaUpdateAction(area)
      expect(update?.inMenu).toBe(true)
      render(
        <AreaTable
          areas={[area]}
          refreshEnabled
          onAction={onAction}
          onEdit={vi.fn()}
          onToggleAutoUpdate={vi.fn()}
          onDelete={vi.fn()}
        />,
      )
      await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
      await userEvent.click(screen.getByRole('menuitem', { name: update?.label }))
      expect(onAction).toHaveBeenCalledWith(area, 'refresh')
    })

    it('does not refer to an unavailable update while work is running', async () => {
      mocks.plan.mockResolvedValue(
        makePlan({
          warnings: [
            { code: 'redownload_needed', params: { area: 'region-a', source: 'region-a', download_bytes: 1024 } },
          ],
        }),
      )
      renderDialog({ mode: 'edit', area: makeArea({ state: 'working' }), offered: WITH_OFFLINE })
      await userEvent.click(checkbox(/^Höhendaten/))
      expect(await screen.findByText(/Prüfe den Gebietsstatus/, {}, PLAN_WAIT)).not.toHaveTextContent('Aktualisieren')
      expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    })

    it('does not present a partial tile estimate as a total for multiple areas', async () => {
      const plan = offlinePlan({})
      plan.areas.push({ ...offlinePlan({ by_zoom: null }).areas[0], id: 'region-c' })
      mocks.plan.mockResolvedValue(plan)
      renderDialog({ offered: WITH_OFFLINE, initialRegionIds: ['region-b', 'region-c'] })
      await userEvent.click(screen.getByRole('button', { name: 'Nur Offline-Karte' }))
      await waitFor(() => expect(screen.getByRole('button', { name: 'Hinzufügen' })).toBeEnabled(), PLAN_WAIT)
      expect(screen.queryByRole('option', { name: /1,7 GB/ })).not.toBeInTheDocument()
    })

    it('adds the detail level when an area gains the offline map', async () => {
      mocks.plan.mockImplementation(async () => offlinePlan({}))
      renderDialog({ mode: 'edit', area: makeArea(), offered: WITH_OFFLINE })
      await userEvent.click(checkbox(/^Offline-Karte/))
      await userEvent.selectOptions(screen.getByLabelText('Detailstufe'), '12')
      const save = screen.getByRole('button', { name: 'Speichern' })
      await waitFor(() => expect(save).toBeEnabled(), PLAN_WAIT)
      await userEvent.click(save)
      await waitFor(() =>
        expect(mocks.update).toHaveBeenCalledWith(
          'region-a',
          { features: ['osm_data', 'elevation', 'routing_brouter', 'offline_map'], offline_detail: 12 },
          false,
        ),
      )
    })
  })
})
