import { useCareSummary } from './careSummary'
import { PartMaintenance } from './PartMaintenance'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import type { WorkshopQuery, WorkshopRow, WorkshopView } from '@/api/workshop'
import { useWorkshopSelection } from './selection'
import { Parts } from './Parts'
import { PartDetail } from './PartDetail'
import { Timeline } from './Timeline'
import { i18n } from '@/i18n/i18n'
import { detailProps, workshopRow } from '@/test/workshopDetailFixtures'
import { EquipmentComponents } from './detail/EquipmentComponents'

vi.mock('./detail/UnprovenParts', () => ({ UnprovenParts: () => null }))

const hooks = vi.hoisted(() => ({
  pages: vi.fn(),
  workshop: vi.fn(),
  schema: { current: { gearTypes: [] } as object },
}))
vi.mock('@/api/workshop', () => ({ useWorkshopPages: hooks.pages, useWorkshop: hooks.workshop }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'synthetic-owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/lib/gearSchema', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/gearSchema')>()),
  useGearSchema: () => hooks.schema.current,
}))

const start = '2026-03-01T00:00:00Z'
const later = '2026-03-02T00:00:00Z'
const now = '2026-03-31T12:00:00Z'

function part(id: string, name: string, gearId: string, parentId?: string): WorkshopRow {
  const location = {
    state: 'mounted',
    gearId,
    parentId,
    since: start,
    free: false,
    active: true,
    reminders: true,
  } as const
  return {
    target: { kind: 'part', id },
    name,
    typeKey: parentId ? 'bike.tire' : 'bike.wheel',
    review: 'none',
    today: location,
    at: location,
    totals: {},
    lifetime: {},
    group: { partId: id, gearId: 'original-gear', start },
  }
}

const wheel = part('wheel', 'Touring wheel', 'original-gear')
const tire = part('tire', 'Front tire', 'original-gear', 'wheel')
const transferred = part('transferred', 'Transferred tire', 'second-gear')

function view(overrides: Partial<WorkshopView> = {}): WorkshopView {
  return {
    revision: '2',
    view: 'equipment',
    activated: true,
    now,
    zone: 'UTC',
    asOf: now,
    range: {},
    mount: 'current',
    section: 'items',
    items: [wheel, tire, transferred],
    positions: ['front'],
    operations: [],
    intervals: [],
    evidence: [],
    proposals: [],
    conflicts: [],
    legacyConflicts: [],
    counts: {
      events: 0,
      points: 0,
      notices: 0,
      items: 3,
      intervals: 0,
      operations: 0,
      evidence: 0,
      proposals: 0,
      conflicts: 0,
      legacyConflicts: 0,
      audit: 0,
    },
    ...overrides,
  }
}

const success = (page: WorkshopView) => ({ data: { pages: [page] }, isSuccess: true, isPending: false })

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
  hooks.pages.mockReset()
  hooks.workshop.mockReset()
  hooks.schema.current = { gearTypes: [] }
})

it('filters by current maintenance without dropping other intervals or the part’s current equipment', () => {
  // The grouped layout opens details in a dialog even on a wide screen.
  localStorage.setItem('skadia-workshop-parts:synthetic-owner:original-gear', JSON.stringify({ layout: 'groups' }))
  hooks.pages.mockReturnValue(success(view()))
  const warning = vi.fn()
  function Page() {
    const [selected, setSelected] = useState<string | null>(null)
    return (
      <Parts
        query={{ gear: 'original-gear', mount: 'period' }}
        view={view()}
        selection={useWorkshopSelection('UTC', new Date(now))}
        selectedPartId={selected}
        onSelect={setSelected}
        equipmentNames={new Map([['second-gear', 'Second bicycle']])}
        maintenanceFor={() =>
          new Map([
            [
              'transferred',
              {
                tasks: [
                  { id: 'check', label: 'Inspect tread', state: 'overdue', onOpen: warning },
                  { id: 'replace', label: 'Replace tire', state: 'upcoming' },
                ],
              },
            ],
            ['tire', { tasks: [{ id: 'warn', label: 'Check pressure', state: 'warning' }] }],
          ])
        }
        renderDetail={(id, close) => (
          <>
            <p>{id}</p>
            <button type="button" onClick={close}>
              Close part
            </button>
          </>
        )}
      />
    )
  }
  render(
    <MemoryRouter>
      <Page />
    </MemoryRouter>,
  )
  fireEvent.click(screen.getByRole('button', { name: /^filters?$/i }))
  fireEvent.change(screen.getByRole('combobox', { name: /maintenance status|wartungsstand/i }), {
    target: { value: 'due' },
  })
  expect(screen.queryByRole('button', { name: 'Front tire' })).toBeNull()
  expect(screen.getByText(/second bicycle/i)).toBeTruthy()
  expect(screen.getByText('Replace tire')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'Inspect tread' }))
  expect(warning).toHaveBeenCalledOnce()
  const trigger = screen.getByRole('button', { name: 'Transferred tire' })
  trigger.focus()
  fireEvent.click(trigger)
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByText('transferred')).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: 'Close part' }))
  expect(document.activeElement).toBe(trigger)
})

it('uses the former mounting results for both maintenance labels and filters without a period', () => {
  const former = (state: 'due' | 'unclear') => {
    const target = { kind: 'part', id: state }
    const start = '2026-01-01T00:00:00Z'
    return workshopRow('part', state, `Chain ${state}`, {
      care: {
        definitions: [{ id: state, target, name: `Inspect ${state}`, start, zone: 'UTC' }],
        tasks: [{ id: state, target, oneOff: false, state, since: start, primary: 0 }],
        measurements: null,
        forecasts: null,
        series: null,
      },
    })
  }
  const items = [former('due'), former('unclear'), workshopRow('part', 'spare', 'Spare chain')]
  const currentPage = success(view({ items: [wheel] }))
  const formerPage = success(view({ mount: 'former', items }))
  hooks.pages.mockImplementation((request: WorkshopQuery) => (request.mount === 'former' ? formerPage : currentPage))
  // The grouped layout shows the list alone even on a wide screen.
  localStorage.setItem('skadia-workshop-parts:synthetic-owner:bike', JSON.stringify({ layout: 'groups' }))
  const props = detailProps({ rows: [wheel] })
  render(
    <MemoryRouter>
      <EquipmentComponents {...props} equipmentNames={new Map()} />
    </MemoryRouter>,
  )
  fireEvent.click(screen.getByRole('button', { name: /^filters?$/i }))
  fireEvent.change(screen.getByRole('combobox', { name: /mounting status|montagezustand/i }), {
    target: { value: 'former' },
  })
  expect(screen.getByText('Chain unclear')).toBeTruthy()
  const filter = screen.getByRole('combobox', { name: /maintenance status|wartungsstand/i })
  fireEvent.change(filter, { target: { value: 'unknown' } })
  expect(screen.getByText('Chain unclear')).toBeTruthy()
  expect(screen.queryByText('Chain due')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Inspect unclear' }))
  expect(props.links.openNotice).toHaveBeenCalledWith(expect.objectContaining({ id: 'unclear', gearId: 'bike' }))
  fireEvent.change(filter, { target: { value: 'due' } })
  expect(screen.getByText('Chain due')).toBeTruthy()
  expect(screen.queryByText('Chain unclear')).toBeNull()
  fireEvent.change(filter, { target: { value: 'none' } })
  expect(screen.getByText('Spare chain')).toBeTruthy()
  expect(screen.queryByText('Chain due')).toBeNull()
})

function openWheel(row: WorkshopRow) {
  const part = {
    ...row,
    identity: {
      name: row.name,
      typeKey: row.typeKey,
      definition: {
        target: row.target,
        typeKey: row.typeKey,
        template: { key: 'wheel', labels: { de: 'Laufrad' }, slots: [{ key: 'tire', componentType: 'bike.tire' }] },
      },
    },
  }
  hooks.workshop.mockReturnValue({ data: view({ part }) })
  const props = detailProps({ rows: [part] })
  props.links.partId = part.target.id
  return props
}

it('reads a formerly mounted wheel and its stored tire independently of the equipment list', () => {
  const stored = { state: 'stored', free: true, active: false, reminders: true } as const
  const props = openWheel({ ...wheel, today: stored, at: stored })
  const child = { ...tire, today: { ...stored, free: false, parentId: 'wheel' } }
  const former = success(view({ mount: 'former', items: [wheel] }))
  const stock = success(view({ view: 'inventory', mount: 'all', items: [wheel, child] }))
  hooks.pages.mockImplementation((query: WorkshopQuery, enabled: boolean) =>
    query.view === 'inventory' && enabled ? stock : former,
  )
  localStorage.setItem('skadia-workshop-parts:synthetic-owner:bike', JSON.stringify({ mount: 'former' }))
  render(
    <MemoryRouter>
      <EquipmentComponents {...props} rows={[]} equipmentNames={new Map()} />
    </MemoryRouter>,
  )
  const assembly = screen.getByRole('region', { name: i18n.t('workshop.parts.assembly.title') })
  expect(within(assembly).getByRole('button', { name: 'Front tire' })).toBeTruthy()
})

it('waits for complete equipment pages and offers retry on failure before showing the contents', () => {
  const props = openWheel(part('wheel', 'Touring wheel', 'bike'))
  const retry = vi.fn()
  hooks.pages.mockReturnValue(success(view({ items: props.rows.slice() })))
  const page = (pending: boolean, retryParts?: () => void) => (
    <MemoryRouter>
      <EquipmentComponents {...props} equipmentNames={new Map()} partsPending={pending} retryParts={retryParts} />
    </MemoryRouter>
  )
  const { rerender } = render(page(true))
  const assembly = within(screen.getByRole('region', { name: i18n.t('workshop.parts.assembly.title') }))
  expect(assembly.getByRole('status')).toBeTruthy()
  rerender(page(false, retry))
  fireEvent.click(assembly.getByRole('button', { name: i18n.t('common.retry') }))
  expect(retry).toHaveBeenCalledOnce()
  props.rows = [...props.rows, part('tire', 'Front tire', 'bike', 'wheel')]
  rerender(page(false))
  expect(assembly.getByRole('button', { name: 'Front tire' })).toBeTruthy()
  expect(hooks.pages).not.toHaveBeenCalledWith(expect.objectContaining({ view: 'inventory' }), true)
})

it('keeps intervals reachable in the timeline list and requests evidence for the entire section on demand', () => {
  const first = view({
    intervals: [
      {
        partId: 'tire',
        gearId: 'original-gear',
        position: 'front',
        start,
        end: later,
        visible: { start, end: later },
        continuesBefore: true,
        continuesAfter: false,
        atAsOf: false,
        totals: {},
      },
    ],
  })
  hooks.pages.mockImplementation((query: WorkshopQuery) => success(query.section === 'intervals' ? first : view()))
  render(
    <MemoryRouter>
      <Timeline query={{ gear: 'original-gear', from: '2026-03-01', through: '2026-03-31' }} view={first} />
    </MemoryRouter>,
  )
  fireEvent.click(screen.getByRole('button', { name: /^(list|liste)$/i }))
  fireEvent.click(screen.getByRole('button', { name: /front tire/i }))
  expect(hooks.pages).toHaveBeenCalledWith(
    expect.objectContaining({ section: 'evidence', interval: start, from: '2026-03-01', through: '2026-03-31' }),
  )
  fireEvent.click(screen.getByRole('button', { name: /entire interval|ganzen abschnitt/i }))
  expect(hooks.pages).toHaveBeenLastCalledWith(
    expect.objectContaining({ section: 'evidence', interval: start, from: undefined, through: undefined }),
  )
})

it('lets current mounting totals open that exact section of activity evidence', () => {
  hooks.pages.mockReturnValue(success(view()))
  hooks.workshop.mockReturnValue({ data: view({ part: { ...tire, sinceMount: {} } }) })
  function Page() {
    return (
      <PartDetail
        partId="tire"
        query={{ gear: 'original-gear' }}
        selection={useWorkshopSelection('UTC', new Date(now))}
      />
    )
  }
  render(
    <MemoryRouter>
      <Page />
    </MemoryRouter>,
  )
  fireEvent.mouseDown(screen.getByRole('tab', { name: /usage|nutzung/i }), { button: 0, ctrlKey: false })
  fireEvent.click(screen.getByRole('button', { name: /since mounting|seit montage/i }))
  fireEvent.click(screen.getByRole('button', { name: /show activities|aktivitäten anzeigen/i }))
  expect(hooks.pages).toHaveBeenLastCalledWith(
    expect.objectContaining({ part: 'tire', gear: 'original-gear', interval: start, section: 'evidence' }),
  )
})

it('opens each current tire task at its actual equipment from a previous installation', () => {
  const open = vi.fn()
  const target = transferred.target
  const definitions = ['Check pressure', 'Replace tire'].map((name, index) => ({
    id: String(index),
    target,
    name,
    start,
    zone: 'UTC',
  }))
  const row: WorkshopRow = {
    ...transferred,
    care: {
      definitions,
      series: [],
      measurements: [],
      forecasts: [],
      tasks: definitions.map(({ id }) => ({
        id,
        target,
        state: 'overdue',
        oneOff: false,
        since: start,
        primary: 0,
        conditions: [
          {
            state: 'overdue',
            metric: 'distance_m',
            limit: 500000,
            minimum: 510000,
            value: 510000,
            remaining: -10000,
            certainty: 'exact',
            historyGap: false,
            missingReadings: 0,
            source: 'activities',
            complete: true,
          },
        ],
      })),
    },
  }
  function Summary() {
    const care = useCareSummary()
    return <PartMaintenance value={care.parts([row], [], open).get(target.id)} />
  }
  render(<Summary />)
  for (const { name, id } of definitions) {
    fireEvent.click(screen.getByRole('button', { name }))
    expect(open).toHaveBeenLastCalledWith(expect.objectContaining({ id, gearId: 'second-gear', target }))
  }
  expect(screen.getAllByRole('progressbar')).toHaveLength(2)
})

function screenWidth(wide: boolean) {
  vi.stubGlobal(
    'matchMedia',
    vi.fn(() => ({ matches: wide, addEventListener: vi.fn(), removeEventListener: vi.fn() })),
  )
}

function SelectableParts() {
  const [selected, setSelected] = useState<string | null>(null)
  return (
    <Parts
      query={{ gear: 'original-gear', mount: 'period' }}
      view={view()}
      selection={useWorkshopSelection('UTC', new Date(now))}
      selectedPartId={selected}
      onSelect={setSelected}
      renderDetail={id => <p>Detail {id}</p>}
    />
  )
}

it('says in the place of the list that it is empty while a part is open beside it', () => {
  hooks.pages.mockReturnValue(success(view({ items: [] })))
  screenWidth(true)
  function Page() {
    return (
      <Parts
        query={{ mount: 'all' }}
        place="unknown"
        selection={useWorkshopSelection('UTC', new Date(now))}
        selectedPartId="wheel"
        onSelect={vi.fn()}
        renderDetail={id => <p>Detail {id}</p>}
      />
    )
  }
  render(<Page />, { wrapper: MemoryRouter })
  const columns = screen.getByText('Detail wheel').closest('aside')!.parentElement!
  expect(columns).toContainElement(screen.getByText('Bei keinem Teil ist der Einbau unklar.', { exact: false }))
})

it('shows the ways to the first parts only while the equipment has none', () => {
  function Page() {
    return (
      <Parts
        query={{ gear: 'bike' }}
        selection={useWorkshopSelection('UTC', new Date(now))}
        onSelect={vi.fn()}
        firstParts={<button type="button">First parts</button>}
        renderDetail={id => <p>Detail {id}</p>}
      />
    )
  }
  hooks.pages.mockReturnValue(success(view({ items: [] })))
  const empty = render(<Page />, { wrapper: MemoryRouter })
  expect(screen.getByRole('button', { name: 'First parts' })).toBeInTheDocument()
  empty.unmount()
  hooks.pages.mockReturnValue(success(view()))
  render(<Page />, { wrapper: MemoryRouter })
  expect(screen.queryByRole('button', { name: 'First parts' })).toBeNull()
})

it('shows details next to the list on wide screens unless a layout was chosen', () => {
  hooks.pages.mockReturnValue(success(view()))
  screenWidth(true)
  const { unmount } = render(
    <MemoryRouter>
      <SelectableParts />
    </MemoryRouter>,
  )
  const layouts = within(screen.getByRole('group', { name: /parts layout|teileansicht/i }))
  expect(layouts.getByRole('button', { name: /with details|mit details/i })).toHaveAttribute('aria-pressed', 'true')
  fireEvent.click(screen.getByRole('button', { name: 'Front tire' }))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.getByText('Detail tire')).toBeTruthy()
  // The default is not stored, so it can follow the screen; a choice is kept.
  expect(JSON.parse(localStorage.getItem('skadia-workshop-parts:synthetic-owner:original-gear') ?? '{}').layout).toBe(
    undefined,
  )
  fireEvent.click(layouts.getByRole('button', { name: /table|tabelle/i }))
  unmount()
  render(
    <MemoryRouter>
      <SelectableParts />
    </MemoryRouter>,
  )
  expect(screen.getByRole('button', { name: /table|tabelle/i })).toHaveAttribute('aria-pressed', 'true')
})

it('opens part details full screen on narrow screens', () => {
  hooks.pages.mockReturnValue(success(view()))
  screenWidth(false)
  render(
    <MemoryRouter>
      <SelectableParts />
    </MemoryRouter>,
  )
  // The switch between list and table stays in sight. A part opens full screen on phones anyway, so the
  // side-by-side layout is not offered.
  const layout = screen.getByRole('group', { name: /parts layout|teileansicht/i })
  expect(within(layout).getByRole('button', { name: /groups|gruppen/i })).toHaveAttribute('aria-pressed', 'true')
  expect(within(layout).queryByRole('button', { name: /with details|mit details/i })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: /^(filters|filter)$/i }))
  const sheet = screen.getByRole('dialog', { name: /^(filters|filter)$/i })
  fireEvent.click(within(sheet).getByRole('button', { name: /show results|ergebnisse zeigen/i }))
  expect(screen.queryByRole('dialog')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Front tire' }))
  const dialog = screen.getByRole('dialog')
  expect(within(dialog).getByText('Detail tire')).toBeTruthy()
  expect(dialog.querySelector('.h-dvh')).toBeTruthy()
})

it('keeps the detail beside the list in view below the sticky headers, scrolling on its own', () => {
  hooks.pages.mockReturnValue(success(view()))
  screenWidth(true)
  render(
    <MemoryRouter>
      <header
        style={{ position: 'sticky', top: '56px' }}
        ref={element => {
          if (element) Object.defineProperty(element, 'offsetHeight', { configurable: true, value: 140 })
        }}
      />
      <header style={{ position: 'static' }} />
      <SelectableParts />
    </MemoryRouter>,
  )
  fireEvent.click(screen.getByRole('button', { name: 'Front tire' }))
  const aside = screen.getByText('Detail tire').closest('aside') as HTMLElement
  expect(aside).toHaveClass('sticky', 'overflow-y-auto')
  expect(aside.style.top).toBe('208px')
  expect(aside.style.maxHeight).toBe('calc(100dvh - 220px)')
})

it('opens the parts of the account on all of them and offers the places and adding a part in one row', () => {
  hooks.pages.mockReturnValue(success(view({ statusCounts: { all: 3, available: 1 } } as Partial<WorkshopView>)))
  screenWidth(true)
  function Stock() {
    return (
      <Parts
        query={{ view: 'inventory', kind: 'part' }}
        selection={useWorkshopSelection('UTC', new Date(now))}
        onSelect={vi.fn()}
        onChange={vi.fn()}
        place="all"
      />
    )
  }
  render(
    <MemoryRouter>
      <Stock />
    </MemoryRouter>,
  )
  expect(hooks.pages.mock.calls.map(([query]) => (query as WorkshopQuery).status)).toEqual(
    hooks.pages.mock.calls.map(() => undefined),
  )
  const chips = screen.getByRole('group', { name: /where the parts are|wo die teile sind/i })
  expect(within(chips).getByRole('button', { pressed: true })).toHaveTextContent(/^(all|alle) · 3$/i)
  // The chips scroll sideways without a native scrollbar.
  expect(chips.parentElement).toHaveClass('overflow-x-auto', '[scrollbar-width:none]')
  const add = screen.getByRole('button', { name: /add part|teil hinzufügen/i })
  expect(add.parentElement).toBe(chips.parentElement?.parentElement)
  expect(add).toHaveClass('whitespace-nowrap')
  // The full description stays the accessible name; the visible hint is short enough to fit.
  const search = screen.getByRole('searchbox')
  expect(search).toHaveAccessibleName(/part, model or number|teil, modell oder nummer/i)
  expect(search.getAttribute('placeholder')).toMatch(/^(search parts|teile suchen)$/i)
})

it('collapses the filters on phones into one sheet next to the search and the add button', () => {
  hooks.pages.mockReturnValue(success(view()))
  screenWidth(false)
  const onChange = vi.fn()
  function Phone() {
    return (
      <Parts
        query={{ gear: 'original-gear' }}
        view={view()}
        selection={useWorkshopSelection('UTC', new Date(now))}
        onSelect={vi.fn()}
        onChange={onChange}
        maintenanceFor={() => new Map()}
      />
    )
  }
  render(
    <MemoryRouter>
      <Phone />
    </MemoryRouter>,
  )
  expect(screen.getByRole('searchbox')).toBeTruthy()
  expect(screen.queryByRole('combobox')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: /^(add part|teil hinzufügen)$/i }))
  expect(onChange).toHaveBeenCalledWith('create')

  fireEvent.click(screen.getByRole('button', { name: /^(filters|filter)$/i }))
  const sheet = screen.getByRole('dialog', { name: /^(filters|filter)$/i })
  fireEvent.change(within(sheet).getByRole('combobox', { name: /position/i }), { target: { value: 'front' } })
  fireEvent.change(within(sheet).getByRole('combobox', { name: /maintenance status|wartungsstand/i }), {
    target: { value: 'due' },
  })
  fireEvent.click(within(sheet).getByRole('button', { name: /show results|ergebnisse zeigen/i }))
  // The button counts the filters that narrow the list.
  expect(screen.getByRole('button', { name: /^(filters|filter) · 2$/i })).toBeTruthy()
  // The sheet closes without showing results, too.
  fireEvent.click(screen.getByRole('button', { name: /^(filters|filter) · 2$/i }))
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /^(close|schließen)$/i }))
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('names a position of an assembly that shares its name with one of the equipment by its layout', async () => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  hooks.schema.current = gearSchema
  const bike = {
    ...wheel,
    target: { kind: 'gear', id: 'original-gear' },
    name: 'Touring bike',
    typeKey: 'bike',
    definition: { template: gearSchema.templates?.find(entry => entry.key === 'bike') },
  } as unknown as WorkshopRow
  const page = view({ gear: bike, positions: ['cassette', 'drivetrain'] })
  hooks.pages.mockReturnValue(success(page))
  render(
    <MemoryRouter>
      <PartsWithSelection query={{ gear: 'original-gear' }} view={page} onSelect={vi.fn()} />
    </MemoryRouter>,
  )
  fireEvent.click(screen.getByRole('button', { name: /^filters?$/i }))
  const options = [...(screen.getByRole('combobox', { name: /position/i }) as HTMLSelectElement).options]
  const labels = options.slice(1).map(option => option.textContent)
  expect(new Set(labels).size).toBe(labels.length)
  // Only the cassette of the wheel is named with its layout; the equipment's own stays plain.
  expect(labels.filter(label => /\(.+\)$/.test(label ?? ''))).toHaveLength(1)
})

it('leaves the mounting filter to the choice of places', () => {
  screenWidth(true)
  function Stock() {
    return (
      <Parts
        query={{ view: 'inventory', kind: 'part' }}
        selection={useWorkshopSelection('UTC', new Date(now))}
        onSelect={vi.fn()}
        onChange={vi.fn()}
        place="all"
      />
    )
  }
  hooks.pages.mockReturnValue(success(view({ statusCounts: { all: 3, available: 1 } } as Partial<WorkshopView>)))
  render(
    <MemoryRouter>
      <Stock />
    </MemoryRouter>,
  )
  expect(screen.queryByRole('combobox', { name: /mounting|montagezustand/i })).toBeNull()
  expect(screen.getByRole('group', { name: /where the parts are|wo die teile sind/i })).toBeTruthy()
})

it('hides search and filters while the stock is empty and offers adding the first part', () => {
  screenWidth(true)
  const onChange = vi.fn()
  function Stock() {
    return (
      <Parts
        query={{ view: 'inventory', kind: 'part' }}
        selection={useWorkshopSelection('UTC', new Date(now))}
        onSelect={vi.fn()}
        onChange={onChange}
        place="all"
      />
    )
  }
  hooks.pages.mockReturnValue(
    success(
      view({
        items: [],
        positions: [],
        statusCounts: { all: 0, available: 0 },
        counts: { ...view().counts, items: 0 },
      } as Partial<WorkshopView>),
    ),
  )
  render(
    <MemoryRouter>
      <Stock />
    </MemoryRouter>,
  )
  expect(screen.queryByRole('searchbox')).toBeNull()
  expect(screen.queryByRole('group', { name: /where the parts are|wo die teile sind/i })).toBeNull()
  expect(screen.getByText(/no parts to show|keine teile vorhanden/i)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: /add part|teil hinzufügen/i }))
  expect(onChange).toHaveBeenCalledWith('create')
})

it('lists the parts that still need a position and reports the filter', () => {
  const loose = { ...wheel, today: { ...wheel.today, needsPosition: true } } as WorkshopRow
  const placed = { ...wheel, target: { kind: 'part', id: 'placed' }, name: 'Placed wheel' } as WorkshopRow
  placed.today = { ...wheel.today, slot: 'wheel_front', position: 'wheel_front' }
  const page = view({ items: [loose, placed, tire, transferred] })
  hooks.pages.mockReturnValue(success(page))
  const onUnplacedChange = vi.fn()
  render(
    <MemoryRouter>
      <PartsWithSelection
        query={{ gear: 'original-gear' }}
        view={page}
        onSelect={vi.fn()}
        unplaced
        onUnplacedChange={onUnplacedChange}
      />
    </MemoryRouter>,
  )
  const filter = screen.getByRole('combobox', { name: /position/i }) as HTMLSelectElement
  expect(filter.selectedOptions[0].textContent).toMatch(/^(without position|ohne position)$/i)
  expect(screen.getByRole('button', { name: /Touring wheel/ })).toBeTruthy()
  expect(screen.queryByRole('button', { name: /Placed wheel/ })).toBeNull()
  expect(screen.queryByRole('button', { name: /Front tire/ })).toBeNull()
  expect(screen.queryByRole('button', { name: /Transferred tire/ })).toBeNull()
  fireEvent.change(filter, { target: { value: '' } })
  expect(onUnplacedChange).toHaveBeenLastCalledWith(false)
  expect(screen.getByRole('button', { name: /Placed wheel/ })).toBeTruthy()
})

it('opens equipment on its most pressing part beside the list until the panel is closed', () => {
  hooks.pages.mockReturnValue(success(view()))
  screenWidth(true)
  render(
    <MemoryRouter>
      <PartsWithSelection
        query={{ gear: 'original-gear' }}
        onSelect={vi.fn()}
        maintenanceFor={() =>
          new Map([
            [wheel.target.id, { tasks: [{ id: 'a', label: 'True the wheel', state: 'warning', ratio: 0.95 }] }],
            [tire.target.id, { tasks: [{ id: 'b', label: 'Inspect tread', state: 'overdue', ratio: 1.2 }] }],
          ])
        }
        renderDetail={(partId, close) => (
          <button type="button" onClick={close}>
            {`Close ${partId}`}
          </button>
        )}
      />
    </MemoryRouter>,
  )
  fireEvent.click(screen.getByRole('button', { name: `Close ${tire.target.id}` }))
  expect(screen.queryByRole('button', { name: /^Close/ })).toBeNull()
})

function PartsWithSelection(props: Omit<Parameters<typeof Parts>[0], 'selection'>) {
  return (
    <Parts
      renderDetail={partId => <p>{`Detail ${partId}`}</p>}
      {...props}
      selection={useWorkshopSelection('UTC', new Date(now))}
    />
  )
}

it('starts a long account list on a phone with its closed groups', () => {
  const items = Array.from({ length: 30 }, (_, index) => ({
    ...view().items[0],
    target: { kind: 'part' as const, id: `part-${index}` },
    name: `Part ${index}`,
  }))
  hooks.pages.mockReturnValue(success(view({ items })))
  function Page() {
    return <Parts query={{ mount: 'all' }} selection={useWorkshopSelection('UTC', new Date(now))} onSelect={vi.fn()} />
  }
  screenWidth(false)
  render(<Page />, { wrapper: MemoryRouter })
  const group = screen.getByRole('button', { name: /\(30\)/ })
  expect(group).toHaveAttribute('aria-expanded', 'false')
  expect(screen.queryByText('Part 7')).toBeNull()
  fireEvent.click(group)
  expect(screen.getByText('Part 7')).toBeInTheDocument()
  cleanup()
  screenWidth(true)
  render(<Page />, { wrapper: MemoryRouter })
  expect(screen.getByText('Part 7')).toBeInTheDocument()
})

it('shows the part clicked at once while the address still names the one before', () => {
  hooks.pages.mockReturnValue(success(view()))
  screenWidth(true)
  const onSelect = vi.fn()
  const page = (selectedPartId: string) => (
    <MemoryRouter>
      <PartsWithSelection query={{ mount: 'all' }} selectedPartId={selectedPartId} onSelect={onSelect} />
    </MemoryRouter>
  )
  const { rerender } = render(page(wheel.target.id))
  fireEvent.click(screen.getAllByRole('button', { name: new RegExp(`^${tire.name}`) })[0])
  expect(onSelect).toHaveBeenCalledWith(tire.target.id)
  expect(screen.getByText(`Detail ${tire.target.id}`)).toBeInTheDocument()
  expect(screen.queryByText(`Detail ${wheel.target.id}`)).toBeNull()
  // The address decides again as soon as it has followed, also on the way back.
  rerender(page(tire.target.id))
  rerender(page(wheel.target.id))
  expect(screen.getByText(`Detail ${wheel.target.id}`)).toBeInTheDocument()
})

it('combines all alias and searched pages without listing the same part twice', () => {
  hooks.schema.current = {
    gearTypes: [],
    componentTypes: [{ key: 'bike.tire', labelDe: 'Reifen', labels: { en: 'Tire' } }],
  }
  const mainPage = success(view({ items: [tire] }))
  const otherTire = { ...tire, target: { kind: 'part' as const, id: 'spare-tire' }, name: 'Spare tread' }
  const aliasPage = {
    ...success(view({ items: [wheel, tire] })),
    data: { pages: [view({ items: [wheel, tire] }), view({ items: [otherTire] })] },
  }
  hooks.pages.mockImplementation((request: WorkshopQuery) => (request.search ? mainPage : aliasPage))
  render(<PartsWithSelection query={{ search: 'Tire' }} onSelect={vi.fn()} />, { wrapper: MemoryRouter })
  expect(screen.getAllByRole('button', { name: 'Front tire' })).toHaveLength(1)
  expect(screen.getByRole('button', { name: 'Spare tread' })).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: 'Touring wheel' })).toBeNull()
  expect(screen.getByText(i18n.t('workshop.parts.matches', { count: 2 }))).toBeInTheDocument()
})

it('retries both reads for an alias search and ignores that failed read when another search does not need it', () => {
  hooks.schema.current = {
    gearTypes: [],
    componentTypes: [{ key: 'bike.tire', labelDe: 'Reifen', labels: { en: 'Tire' } }],
  }
  const retryMain = vi.fn()
  const retryAlias = vi.fn()
  const tirePage = { ...success(view({ items: [tire] })), refetch: retryMain }
  const wheelPage = { ...success(view({ items: [wheel] })), refetch: retryMain }
  const failedAlias = { isError: true, isPending: false, refetch: retryAlias }
  hooks.pages.mockImplementation((request: WorkshopQuery) =>
    request.search ? (request.search === 'Tire' ? tirePage : wheelPage) : failedAlias,
  )
  render(<PartsWithSelection query={{ search: 'Tire' }} onSelect={vi.fn()} />, { wrapper: MemoryRouter })
  fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
  expect(retryMain).toHaveBeenCalledOnce()
  expect(retryAlias).toHaveBeenCalledOnce()
  fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'Touring wheel' } })
  expect(screen.getByRole('button', { name: 'Touring wheel' })).toBeInTheDocument()
  expect(screen.queryByRole('alert')).toBeNull()
})

it('uses a historical assembly snapshot only when every loaded page agrees on its revision and time', () => {
  const props = openWheel(wheel)
  const wheelWithIdentity = props.rows[0]
  hooks.workshop.mockReturnValue({ data: view({ part: wheelWithIdentity, asOf: start }) })
  const fallback = success(view({ items: [wheel, { ...tire, name: 'Equipment tire' }], asOf: start }))
  const inventoryPage = view({ items: [wheel], asOf: start })
  let inventory = {
    ...success(inventoryPage),
    hasNextPage: true,
    data: { pages: [inventoryPage] },
  }
  hooks.pages.mockImplementation((request: WorkshopQuery) => (request.gear ? fallback : inventory))
  function History() {
    return (
      <Parts
        query={{ view: 'inventory', kind: 'part' }}
        selection={useWorkshopSelection('UTC', new Date(now))}
        selectedPartId={wheel.target.id}
        onSelect={vi.fn()}
      />
    )
  }
  const page = () => (
    <MemoryRouter initialEntries={['/?asOf=2026-03-01']}>
      <History />
    </MemoryRouter>
  )
  const { rerender } = render(page())
  const assembly = () => within(screen.getByRole('region', { name: i18n.t('workshop.parts.assembly.title') }))
  expect(assembly().getByRole('button', { name: 'Equipment tire' })).toBeInTheDocument()
  for (const inconsistent of [{ revision: '3' }, { asOf: later }]) {
    inventory = {
      ...inventory,
      hasNextPage: false,
      data: { pages: [inventoryPage, view({ items: [tire], asOf: start, ...inconsistent })] },
    }
    rerender(page())
    expect(assembly().getByRole('button', { name: 'Equipment tire' })).toBeInTheDocument()
  }
  inventory = {
    ...inventory,
    data: { pages: [inventoryPage, view({ items: [tire], asOf: start })] },
  }
  rerender(page())
  expect(assembly().getByRole('button', { name: 'Front tire' })).toBeInTheDocument()
  expect(assembly().queryByRole('button', { name: 'Equipment tire' })).toBeNull()
})
