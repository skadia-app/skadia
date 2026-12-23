import { useCareSummary } from './careSummary'
import { PartMaintenance } from './PartMaintenance'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import type { WorkshopQuery, WorkshopRow, WorkshopView } from '@/api/workshop'
import { useWorkshopSelection } from './selection'
import { Parts } from './Parts'
import { PartDetail } from './PartDetail'
import { Timeline } from './Timeline'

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
  localStorage.clear()
  hooks.pages.mockReset()
  hooks.workshop.mockReset()
  hooks.schema.current = { gearTypes: [] }
})

it('filters by current maintenance without dropping other intervals or the part’s current equipment', () => {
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
        maintenance={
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

it('keeps the layout that was chosen', () => {
  hooks.pages.mockReturnValue(success(view()))
  const { unmount } = render(
    <MemoryRouter>
      <SelectableParts />
    </MemoryRouter>,
  )
  const layouts = within(screen.getByRole('group', { name: /parts layout|teileansicht/i }))
  expect(layouts.getByRole('button', { name: /groups|gruppen/i })).toHaveAttribute('aria-pressed', 'true')
  fireEvent.click(layouts.getByRole('button', { name: /table|tabelle/i }))
  unmount()
  render(
    <MemoryRouter>
      <SelectableParts />
    </MemoryRouter>,
  )
  expect(screen.getByRole('button', { name: /table|tabelle/i })).toHaveAttribute('aria-pressed', 'true')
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

function PartsWithSelection(props: Omit<Parameters<typeof Parts>[0], 'selection'>) {
  return (
    <Parts
      renderDetail={partId => <p>{`Detail ${partId}`}</p>}
      {...props}
      selection={useWorkshopSelection('UTC', new Date(now))}
    />
  )
}
