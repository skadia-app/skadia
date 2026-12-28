import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type {
  WorkshopCounter,
  WorkshopEvidence,
  WorkshopInterval,
  WorkshopLocation,
  WorkshopMetric,
  WorkshopOperation,
  WorkshopQuery,
  WorkshopRow,
  WorkshopTotals,
  WorkshopView,
} from '@/api/workshop'
import { ModalShell } from '@/components/ui/ModalShell'
import { i18n } from '@/i18n/i18n'
import { PartDetail, type PartDetailProps } from './PartDetail'
import { PartMaintenance } from './PartMaintenance'
import type { WorkshopPartMaintenance } from './partPresentation'
import { useWorkshopSelection } from './selection'

const hooks = vi.hoisted(() => ({ pages: vi.fn(), workshop: vi.fn(), start: vi.fn() }))
vi.mock('./PartDocuments', () => ({ PartDocuments: () => <p>Documents stub</p> }))
vi.mock('./WorkshopConfirmation', () => ({ useConfirmation: () => ({ start: hooks.start }) }))
vi.mock('@/api/workshop', () => ({ useWorkshopPages: hooks.pages, useWorkshop: hooks.workshop }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'synthetic-owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/lib/gearSchema', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/gearSchema')>()),
  useGearSchema: () => ({ gearTypes: [], componentTypes: [], attributes: [], optionSets: [] }),
}))

const day = (value: string) => `${value}T00:00:00Z`
const now = day('2026-06-01')
const mountedFirst = day('2026-02-01')
const mountedSecond = day('2026-05-01')

function counter(value: number): WorkshopCounter {
  const evidence = { value, minimum: value, missing: 0, conflicts: 0, provisional: false }
  return {
    value,
    minimum: value,
    unattributed: 0,
    source: 'activities',
    complete: true,
    certainty: 'exact',
    historyGap: false,
    missingReadings: 0,
    conflict: false,
    estimated: false,
    provisional: false,
    before: evidence,
    after: evidence,
  }
}

function totals(values: Partial<Record<WorkshopMetric, number>>): WorkshopTotals {
  return Object.fromEntries(Object.entries(values).map(([key, value]) => [key, counter(value)]))
}

const location = (gearId: string, since: string, position: string): WorkshopLocation => ({
  state: 'mounted',
  gearId,
  position,
  slot: position,
  since,
  free: false,
  active: true,
  reminders: true,
})

// One ride per mounting section: 30 km on the first bike, 40 km in storage, 20 km on the second bike, then
// 10 km after returning to the first bike. The selected range covers the last two rides.
const tire: WorkshopRow = {
  target: { kind: 'part', id: 'tire' },
  name: 'Front tire',
  number: 42,
  typeKey: 'bike.tire',
  brand: 'Synthetic',
  model: 'Trail 2.4',
  review: 'none',
  today: location('first-bike', mountedSecond, 'rear'),
  at: location('first-bike', mountedFirst, 'front'),
  group: { partId: 'tire', gearId: 'first-bike', start: mountedFirst },
  totals: totals({ distance_m: 30000, elevation_gain_m: 500, activity_count: 2 }),
  lifetime: totals({ distance_m: 60000, elevation_gain_m: 1100, activity_count: 3 }),
  sinceMount: totals({ distance_m: 10000, elevation_gain_m: 150, activity_count: 1 }),
}

const counts = {
  events: 0,
  points: 0,
  notices: 0,
  items: 1,
  intervals: 2,
  operations: 0,
  evidence: 0,
  proposals: 0,
  conflicts: 0,
  legacyConflicts: 0,
  audit: 0,
}

function view(overrides: Partial<WorkshopView> = {}): WorkshopView {
  return {
    revision: '1',
    view: 'part',
    activated: true,
    now,
    zone: 'UTC',
    asOf: now,
    range: {},
    mount: 'period',
    section: 'items',
    part: tire,
    items: [tire],
    positions: [],
    operations: [],
    intervals: [],
    evidence: [],
    proposals: [],
    conflicts: [],
    legacyConflicts: [],
    counts,
    ...overrides,
  }
}

const sections: WorkshopInterval[] = [
  {
    partId: 'tire',
    gearId: 'first-bike',
    position: 'front',
    start: mountedFirst,
    end: day('2026-03-01'),
    visible: { start: mountedFirst, end: day('2026-03-01') },
    continuesBefore: false,
    continuesAfter: false,
    atAsOf: false,
    totals: totals({ distance_m: 30000, moving_time_s: 3600, activity_count: 1 }),
  },
  {
    partId: 'tire',
    gearId: 'second-bike',
    position: 'rear',
    start: day('2026-03-15'),
    end: day('2026-04-15'),
    visible: { start: day('2026-03-15'), end: day('2026-04-15') },
    continuesBefore: false,
    continuesAfter: false,
    atAsOf: false,
    totals: totals({ distance_m: 20000, moving_time_s: 3600, activity_count: 1 }),
  },
]

const operations: WorkshopOperation[] = [
  { id: 'op-1', kind: 'move', at: day('2026-05-01'), revision: '1', requestId: 'r' } as unknown as WorkshopOperation,
]

function evidence(count: number): WorkshopEvidence[] {
  return Array.from({ length: count }, (_, index) => ({
    target: { kind: 'part', id: 'tire' },
    gearId: 'first-bike',
    activityId: `ride-${index + 1}`,
    // The first activity has a title; the others are named by their start.
    activityTitle: index === 0 ? 'Morning loop' : undefined,
    sessionId: `session-${index + 1}`,
    startedAt: day(`2026-05-0${index + 1}`),
    suppressed: false,
    provisional: false,
    readings: {
      distance_m: { value: 10000, source: 'recorded' },
      elevation_gain_m: { value: 150, source: 'recorded' },
    },
  }))
}

const success = (page: WorkshopView) => ({
  data: { pages: [page] },
  isSuccess: true,
  isPending: false,
  isFetching: false,
  hasNextPage: false,
})

/** A layout with a named sealant position, as a personal layout may have. */
function labelled<T extends { slots?: { key: string }[] }>(template: T | undefined) {
  return (
    template && {
      ...template,
      slots: template.slots?.map(slot => (slot.key === 'sealant' ? { ...slot, labels: { en: 'Sealant' } } : slot)),
    }
  )
}

const equipmentNames = new Map([
  ['first-bike', 'First bicycle'],
  ['second-bike', 'Second bicycle'],
])

function respond(row: WorkshopRow = tire, intervals = sections) {
  hooks.workshop.mockReturnValue({ data: view({ part: row }), isError: false })
  hooks.pages.mockImplementation((request: WorkshopQuery) => {
    switch (request.section) {
      case 'evidence': {
        // Evidence follows the same restriction as the totals it explains.
        const count = request.interval ? 1 : request.from ? 2 : 3
        return success(view({ section: 'evidence', evidence: evidence(count), counts: { ...counts, evidence: count } }))
      }
      case 'operations':
        return success(view({ section: 'operations', operations }))
      default:
        return success(view({ section: 'intervals', intervals, items: [row] }))
    }
  })
}

function Harness({ props = {} }: { props?: Partial<PartDetailProps> }) {
  const selection = useWorkshopSelection('UTC', new Date(now))
  const where = useLocation()
  return (
    <>
      <PartDetail
        partId="tire"
        query={{ gear: 'first-bike' }}
        selection={selection}
        equipmentNames={equipmentNames}
        positionLabel={position => (position === 'front' ? 'Front' : 'Rear')}
        {...props}
      />
      <div data-testid="search">{where.search}</div>
    </>
  )
}

function show(search = '', props: Partial<PartDetailProps> = {}) {
  return render(
    <MemoryRouter initialEntries={[`/gear${search}`]}>
      <Harness props={props} />
    </MemoryRouter>,
  )
}

const tab = (name: RegExp) => screen.getByRole('tab', { name })
const lastEvidence = () =>
  hooks.pages.mock.calls
    .map(([request]) => request as WorkshopQuery)
    .filter(request => request.section === 'evidence')
    .at(-1)
const links = () => screen.queryAllByRole('link').filter(link => link.getAttribute('href')?.startsWith('/activities/'))
const status = () => screen.getByText(/^(Mounted|New|Stored|Retired) ·/).textContent

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

afterEach(() => {
  hooks.pages.mockReset()
  hooks.workshop.mockReset()
})

it('shows usage for the selected range, the lifetime and since mounting, each with its own linked activities', async () => {
  respond()
  const user = userEvent.setup()
  show('?from=2026-05-01&through=2026-05-31')
  expect(hooks.workshop).toHaveBeenCalledWith(
    expect.objectContaining({
      view: 'part',
      part: 'tire',
      gear: 'first-bike',
      from: '2026-05-01',
      through: '2026-05-31',
      mount: 'period',
    }),
    true,
  )
  await user.click(tab(/^usage$/i))
  const scope = (name: RegExp) => screen.getByRole('button', { name })
  expect(scope(/^in period$/i).getAttribute('aria-pressed')).toBe('true')
  expect(screen.getByText('30.0 km')).toBeTruthy()
  expect(screen.getByText('500 m')).toBeTruthy()
  await user.click(scope(/^show activities$/i))
  expect(links()).toHaveLength(2)
  expect(links().map(link => link.textContent)).toEqual(['Morning loop', expect.stringMatching(/May 2, 2026/)])
  expect(lastEvidence()).toEqual(
    expect.objectContaining({ section: 'evidence', part: 'tire', from: '2026-05-01', through: '2026-05-31' }),
  )

  await user.click(scope(/^lifetime$/i))
  expect(screen.getByText('60.0 km')).toBeTruthy()
  expect(screen.getByText('1,100 m')).toBeTruthy()
  expect(screen.queryByText('30.0 km')).toBeNull()
  expect(links()).toHaveLength(0)
  await user.click(scope(/^show activities$/i))
  expect(links()).toHaveLength(3)
  const lifetime = lastEvidence() as WorkshopQuery
  expect(lifetime).toEqual(expect.objectContaining({ section: 'evidence', part: 'tire' }))
  expect(lifetime.from).toBeUndefined()
  expect(lifetime.through).toBeUndefined()

  await user.click(scope(/^since mounting$/i))
  expect(screen.getByText('10.0 km')).toBeTruthy()
  expect(screen.getByText('150 m')).toBeTruthy()
  await user.click(scope(/^show activities$/i))
  expect(links()).toHaveLength(1)
  expect(lastEvidence()).toEqual(
    expect.objectContaining({ section: 'evidence', part: 'tire', gear: 'first-bike', interval: mountedSecond }),
  )
})

it('opens on the whole usage with its opening balance when no period is chosen, even without a ride', async () => {
  const opening = { target: tire.target, at: day('2026-01-10'), value: 5_000_000, source: 'user', estimated: false }
  const distance = { ...counter(5_000_000), opening }
  respond({
    ...tire,
    totals: totals({ distance_m: 0, activity_count: 0 }),
    lifetime: { ...totals({ activity_count: 0 }), distance_m: distance },
  })
  const user = userEvent.setup()
  show()
  await user.click(tab(/^usage$/i))
  expect(screen.getByRole('button', { name: /^lifetime$/i }).getAttribute('aria-pressed')).toBe('true')
  expect(screen.getByText(/^Opening balance 5,000(\.0)? km on Jan 10, 2026$/)).toBeTruthy()
  // The period belongs to one total only, so its control appears with that total.
  expect(screen.queryByRole('combobox', { name: 'Usage period' })).toBeNull()
  await user.click(screen.getByRole('button', { name: /^in period$/i }))
  expect(screen.getByRole('combobox', { name: 'Usage period' })).toBeTruthy()
  expect(screen.queryByText(/^Opening balance/)).toBeNull()
})

it('names place and start of the running span and shows direct and assembly mounting once when they coincide', async () => {
  const since = day('2026-05-01')
  const inWheel = { ...tire.today, parentId: 'wheel', since, directSince: since }
  const parts = [{ ...tire, target: { kind: 'part' as const, id: 'wheel' }, name: 'Spare wheel' }]
  const row = { ...tire, today: inWheel, at: inWheel, sinceDirect: tire.sinceMount }
  respond(row)
  const user = userEvent.setup()
  const { unmount } = show('', { parts })
  await user.click(tab(/^usage$/i))
  await user.click(screen.getByRole('button', { name: /^since mounting$/i }))
  expect(screen.getByText(/^First bicycle · Spare wheel · .*Since May 1, 2026$/)).toBeTruthy()
  expect(screen.queryByRole('button', { name: /^since attachment$/i })).toBeNull()
  const perEquipment = screen.getByRole('heading', { name: 'Usage per equipment' }).closest('section') as HTMLElement
  expect(within(perEquipment).getByText('First bicycle').textContent).toContain('Mounted now')
  expect(within(perEquipment).getByText('Second bicycle').textContent).not.toContain('Mounted now')
  unmount()

  const earlier = { ...inWheel, directSince: day('2026-04-01') }
  respond({ ...row, today: earlier, at: earlier })
  show('', { parts })
  await user.click(tab(/^usage$/i))
  await user.click(screen.getByRole('button', { name: /^since attachment$/i }))
  expect(screen.getByText(/^Spare wheel · .*Since Apr 1, 2026$/)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: /^since mounting$/i }))
  expect(screen.getByText('First bicycle · Since May 1, 2026')).toBeTruthy()
})

it('shows the lifetime figures and all linked activities when no range is selected', async () => {
  respond()
  const user = userEvent.setup()
  show()
  await user.click(tab(/^usage$/i))
  await user.click(screen.getByRole('button', { name: /^lifetime$/i }))
  await user.click(screen.getByRole('button', { name: /^show activities$/i }))
  expect(links().map(link => link.getAttribute('href'))).toEqual([
    '/activities/ride-1',
    '/activities/ride-2',
    '/activities/ride-3',
  ])
})

it('reads lists of the part in full pages, whatever its own record needs', async () => {
  respond()
  const user = userEvent.setup()
  show('?from=2026-05-01&through=2026-05-31')
  await user.click(tab(/^usage$/i))
  await user.click(screen.getByRole('button', { name: /^show activities$/i }))
  await user.click(tab(/^history$/i))
  const lists = hooks.pages.mock.calls.map(([request]) => request as WorkshopQuery)
  for (const section of ['evidence', 'intervals', 'operations'])
    expect(
      lists.some(request => request.section === section),
      section,
    ).toBe(true)
  expect(lists.filter(request => request.limit !== undefined && request.limit < 50)).toEqual([])
})

it('limits the evidence to one metric when its total is chosen', async () => {
  respond()
  const user = userEvent.setup()
  show()
  await user.click(tab(/^usage$/i))
  await user.click(screen.getByRole('button', { name: /show activities for elevation gain/i }))
  const rows = within(screen.getAllByRole('list')[0]).getAllByRole('listitem')
  expect(rows.length).toBeGreaterThan(0)
  for (const row of rows) {
    expect(
      within(row)
        .getAllByRole('term')
        .map(term => term.textContent),
    ).toEqual(['Elevation gain'])
  }
})

it('shows the part with number and current place, offering swap but no past entry in today’s view', async () => {
  respond()
  show('', { onChange: vi.fn() })
  expect(screen.getByRole('heading', { name: /Front tire\s*#42/ })).toBeTruthy()
  expect(status()).toBe('Mounted · First bicycle · Rear')
  expect(screen.getByText(/^Since /)).toBeTruthy()
  const actions = screen.getByRole('button', { name: /^swap$/i }).parentElement?.parentElement
  expect(
    [...(actions?.querySelectorAll('button') ?? [])].map(
      button => button.getAttribute('aria-label') ?? button.textContent,
    ),
  ).toEqual(['Swap', 'Log maintenance', 'More actions for Front tire'])
  // The main actions keep their labels on one line and wrap as a pair beside the menu on a narrow panel.
  const main = screen.getByRole('button', { name: /^swap$/i }).parentElement
  expect(main).toHaveClass('flex-wrap')
  expect(main).not.toContainElement(screen.getByRole('button', { name: 'More actions for Front tire' }))
  for (const name of [/^swap$/i, /^log maintenance$/i])
    expect(screen.getByRole('button', { name })).toHaveClass('whitespace-nowrap')
  expect(screen.queryByRole('button', { name: /add a past entry/i })).toBeNull()
  expect(screen.queryByRole('tab', { name: /^measurements$/i })).toBeNull()
})

it('names the position with the layout of the equipment holding the part when the page names none', () => {
  const pedals: WorkshopRow = { ...tire, today: location('first-bike', mountedSecond, 'pedals') }
  respond(pedals)
  const bike: WorkshopRow = {
    ...tire,
    target: { kind: 'gear', id: 'first-bike' },
    name: 'First bicycle',
    typeKey: 'bike',
    definition: {
      template: { key: 'bike', slots: [{ key: 'pedals', componentType: 'bike.pedals', labels: { en: 'Pedals' } }] },
    } as unknown as WorkshopRow['definition'],
  }
  hooks.workshop.mockImplementation((request: WorkshopQuery) => ({
    data: view(request.view === 'equipment' ? { gear: bike } : { part: pedals }),
    isError: false,
  }))
  show('', { positionLabel: undefined })
  expect(hooks.workshop).toHaveBeenCalledWith(expect.objectContaining({ view: 'equipment', gear: 'first-bike' }), true)
  expect(status()).toBe('Mounted · First bicycle · Pedals')
})

it('offers a position to a mounted part that can still take one', async () => {
  const loose: WorkshopRow = {
    ...tire,
    typeKey: 'bike.wheel',
    today: { ...location('first-bike', mountedSecond, ''), position: undefined, slot: undefined, needsPosition: true },
  }
  respond(loose)
  const bike: WorkshopRow = {
    ...tire,
    target: { kind: 'gear', id: 'first-bike' },
    name: 'First bicycle',
    typeKey: 'bike',
    definition: {
      template: { key: 'bike', slots: [{ key: 'wheel_front', componentType: 'bike.wheel' }] },
    } as unknown as WorkshopRow['definition'],
  }
  hooks.workshop.mockImplementation((request: WorkshopQuery) => ({
    data: view(request.view === 'equipment' ? { gear: bike } : { part: loose }),
    isError: false,
  }))
  const onChange = vi.fn()
  const user = userEvent.setup()
  const { unmount } = show('', { onChange })
  expect(status()).toBe('Mounted · First bicycle')
  await user.click(screen.getByRole('button', { name: 'Assign position' }))
  expect(onChange).toHaveBeenLastCalledWith('position', expect.objectContaining({ name: 'Front tire' }))
  unmount()
  // A part the layout has no position for stays as it is.
  hooks.workshop.mockImplementation((request: WorkshopQuery) => ({
    data: view(
      request.view === 'equipment'
        ? { gear: bike }
        : { part: { ...loose, today: { ...loose.today, needsPosition: undefined } } },
    ),
    isError: false,
  }))
  show('', { onChange })
  expect(screen.queryByRole('button', { name: 'Assign position' })).toBeNull()
})

it('reads an earlier date as read-only, offers a past entry and keeps today’s tasks reachable at their own place', async () => {
  respond()
  const onChange = vi.fn()
  const openTask = vi.fn()
  const user = userEvent.setup()
  const maintenance: WorkshopPartMaintenance = {
    tasks: [{ id: 'check', label: 'Inspect tread', state: 'overdue', onOpen: openTask }],
  }
  const at = '2026-02-10T23:59:59.999999Z'
  hooks.workshop.mockReturnValue({ data: view({ asOf: at }) })
  show('?asOf=2026-02-10', { onChange, maintenance })
  expect(status()).toBe('Mounted · First bicycle · Front')
  expect(screen.queryByRole('button', { name: /^swap$/i })).toBeNull()
  expect(screen.queryByRole('button', { name: /log maintenance/i })).toBeNull()
  expect(screen.queryByRole('button', { name: /more actions/i })).toBeNull()
  expect(screen.getByText(/^status today$/i)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Inspect tread' }))
  expect(openTask).toHaveBeenCalledOnce()
  await user.click(screen.getByRole('button', { name: /add a past entry/i }))
  expect(onChange).toHaveBeenCalledExactlyOnceWith('backdate', tire, undefined, { at })
})

it('limits the lookup to the equipment holding an imported assembly at the activity instant', () => {
  const at = '2026-04-15T13:14:15.123Z'
  const hub = {
    ...tire,
    target: { kind: 'part', id: 'hub' },
    name: 'Rear hub',
    typeKey: 'bike.hub',
    at: location('second-bike', mountedFirst, 'rear'),
  }
  const cassette = { ...tire, name: 'Cassette', at: { ...hub.at, parentId: 'hub' } }
  hooks.workshop.mockReturnValue({ data: view({ part: hub, asOf: at }) })
  hooks.pages.mockReturnValue(success(view({ items: [hub, cassette], asOf: at })))
  show('?activity=ride', { partId: 'hub', parts: [] })
  expect(hooks.pages).toHaveBeenCalledWith(
    expect.objectContaining({ view: 'equipment', gear: 'second-bike', mount: 'asOf', asOf: at }),
    true,
  )
  expect(within(screen.getByRole('region', { name: 'Assembly' })).getByText('Cassette')).toBeTruthy()
})

it('skips the historical assembly lookup for a consumed fill', () => {
  const sealant: WorkshopRow = {
    ...tire,
    typeKey: 'bike.tubeless_sealant',
    fill: { refilledMl: 0 },
    at: { state: 'consumed', active: false, free: false, reminders: false },
  }
  respond(sealant)
  show('?asOf=2026-02-10', { query: { view: 'inventory' } })
  expect(hooks.pages).not.toHaveBeenCalledWith(expect.objectContaining({ view: 'inventory' }), true)
  expect(screen.queryByRole('region', { name: 'Assembly' })).toBeNull()
})

it('starts a past inventory entry at the resolved activity instant even with an older date in the URL', async () => {
  respond()
  const at = '2026-04-15T13:14:15.123Z'
  hooks.workshop.mockReturnValue({ data: view({ asOf: at }) })
  const onChange = vi.fn()
  show('?activity=ride&asOf=2026-02-10', { query: { view: 'inventory' }, onChange })
  await userEvent.setup().click(screen.getByRole('button', { name: /add a past entry/i }))
  expect(onChange).toHaveBeenCalledExactlyOnceWith('backdate', tire, undefined, { at })
})

it('shows the part at an earlier day chosen in its history and leaves the page as it is', async () => {
  respond()
  const user = userEvent.setup()
  const onChange = vi.fn()
  show('?from=2026-01-01&through=2026-06-30', { onChange })
  await user.click(tab(/^history$/i))
  await user.click(screen.getByRole('button', { name: /^list$/i }))
  await user.click(screen.getByRole('button', { name: /Front tire #42 · Feb 1, 2026 to Mar 1, 2026/ }))
  expect(screen.getByRole('heading', { name: 'Front tire #42', level: 4 })).toBeTruthy()
  await user.click(screen.getByRole('button', { name: /view at mounting time/i }))
  const search = () => screen.getByTestId('search').textContent
  expect(search()).toBe('?from=2026-01-01&through=2026-06-30')
  expect(status()).toBe('Mounted · First bicycle · Front')
  expect(screen.getByRole('status')).toHaveTextContent('State of this part on Feb 1, 2026')
  // Nothing is changed at a past day; a past entry starts with it.
  expect(screen.queryByRole('button', { name: /^swap$/i })).toBeNull()
  await user.click(screen.getByRole('button', { name: /add a past entry/i }))
  expect(onChange).toHaveBeenCalledExactlyOnceWith(
    'backdate',
    expect.objectContaining({ name: 'Front tire' }),
    undefined,
    {
      at: mountedFirst,
    },
  )
  await user.click(screen.getByRole('button', { name: 'Leave this date' }))
  expect(status()).toBe('Mounted · First bicycle · Rear')
  expect(search()).toBe('?from=2026-01-01&through=2026-06-30')
})

it('opens the snapshot of a recorded change from the history list', async () => {
  respond()
  const user = userEvent.setup()
  show()
  await user.click(tab(/^history$/i))
  // A change recorded at midnight carries its date only.
  await user.click(screen.getByRole('button', { name: 'May 1, 2026' }))
  expect(screen.getByRole('status')).toHaveTextContent('State of this part on May 1, 2026')
  expect(screen.getByTestId('search').textContent).toBe('')
})

it('lists maintenance taken over from older records among the changes, with its booked cost', async () => {
  respond()
  const base = hooks.pages.getMockImplementation()!
  hooks.pages.mockImplementation((request: WorkshopQuery) =>
    request.section === 'events'
      ? success(
          view({
            section: 'events',
            events: [
              {
                id: 'old-service',
                legacy: true,
                target: { kind: 'part', id: 'tire' },
                at: day('2026-03-10'),
                order: 1,
                description: 'Sealant topped up',
              },
              // Recorded in the workshop: its operation is already listed.
              {
                id: 'new-service',
                operationId: 'op-2',
                target: { kind: 'part', id: 'tire' },
                at: day('2026-04-01'),
                order: 2,
              },
            ],
          }),
        )
      : base(request),
  )
  hooks.workshop.mockImplementation((request: WorkshopQuery) =>
    request.view === 'costs'
      ? {
          data: view({
            costs: {
              totals: null,
              relatedPurchases: null,
              issues: null,
              receipts: null,
              operations: null,
              receiptOperations: null,
              postings: [
                {
                  id: 'p1',
                  kind: 'service',
                  state: 'booked',
                  amount: '12.50',
                  currency: 'EUR',
                  serviceId: 'old-service',
                },
                { id: 'p2', kind: 'service', state: 'booked', amount: '99.00', currency: 'EUR', serviceId: 'other' },
              ],
            },
          }),
          isError: false,
        }
      : { data: view({ part: tire }), isError: false },
  )
  const user = userEvent.setup()
  show()
  await user.click(tab(/^history$/i))
  const items = within(screen.getByRole('heading', { name: 'Changes' }).parentElement as HTMLElement).getAllByRole(
    'listitem',
  )
  expect(items.map(item => item.textContent)).toEqual([
    expect.stringMatching(/^Maintenance logged.*Sealant topped up.*€12\.50.*Mar 10, 2026/),
    expect.stringMatching(/^Mounting change.*May 1, 2026/),
  ])
  expect(hooks.workshop).toHaveBeenCalledWith(expect.objectContaining({ view: 'costs', part: 'tire' }), true)
})

it('calls only work done maintenance, not the setup of a task or series', async () => {
  respond()
  const base = hooks.pages.getMockImplementation()!
  const operation = (order: number, service: object) => ({
    id: `op-${order}`,
    kind: 'service',
    at: day(`2026-04-0${order}`),
    order,
    target: { kind: 'part', id: 'tire' },
    data: { service },
  })
  hooks.pages.mockImplementation((request: WorkshopQuery) =>
    request.section === 'operations'
      ? success(
          view({
            section: 'operations',
            operations: [
              operation(1, { task: { name: 'Check sealant' } }),
              operation(2, { series: { name: 'Tread depth' } }),
              operation(3, { point: { seriesId: 'op-2', value: 3 } }),
              operation(4, { event: { description: 'Sealant topped up' } }),
            ] as unknown as WorkshopOperation[],
          }),
        )
      : base(request),
  )
  show()
  await userEvent.setup().click(tab(/^history$/i))
  const list = screen.getByRole('heading', { name: 'Changes' }).parentElement?.querySelector('ol')
  expect([...(list?.children ?? [])].map(item => item.textContent)).toEqual([
    expect.stringMatching(/^Maintenance plannedCheck sealant/),
    expect.stringMatching(/^Measurement series set upTread depth/),
    expect.stringMatching(/^Reading recorded/),
    expect.stringMatching(/^Maintenance loggedSealant topped up/),
  ])
})

it('names a cost entry, its amount and a receipt deleted since, at the date it was booked', async () => {
  respond()
  const base = hooks.pages.getMockImplementation()!
  hooks.pages.mockImplementation((request: WorkshopQuery) =>
    request.section === 'operations'
      ? success(
          view({
            section: 'operations',
            receipts: [{ id: 'bill', deleted: true }],
            operations: [
              {
                id: 'op-cost',
                kind: 'cost',
                at: day('2026-02-22'),
                order: 1,
                target: { kind: 'part', id: 'tire' },
                data: {
                  cost: {
                    posting: {
                      kind: 'service',
                      state: 'booked',
                      amount: '89.00',
                      currency: 'EUR',
                      receiptIds: ['bill'],
                    },
                  },
                },
              } as unknown as WorkshopOperation,
              {
                id: 'op-timed',
                kind: 'cost',
                at: '2026-02-23T10:30:00Z',
                order: 1,
                target: { kind: 'part', id: 'tire' },
                data: { cost: { posting: { kind: 'service', state: 'included' } } },
              } as unknown as WorkshopOperation,
            ],
          }),
        )
      : base(request),
  )
  const user = userEvent.setup()
  show()
  await user.click(tab(/^history$/i))
  const list = screen.getByRole('heading', { name: 'Changes' }).parentElement?.querySelector('ol')
  expect([...(list?.children ?? [])].map(item => item.textContent)).toEqual([
    'Booking€89.00Receipt deletedFeb 22, 2026',
    expect.stringMatching(/^Booking.*Feb 23, 2026, 10:30 AM$/),
  ])
  expect(screen.queryByText(/^cost$/)).toBeNull()
})

it('moves between the detail tabs with the arrow keys and shows the matching panel', async () => {
  respond()
  const user = userEvent.setup()
  show()
  const maintenance = tab(/^maintenance$/i)
  maintenance.focus()
  expect(maintenance.getAttribute('aria-selected')).toBe('true')
  await user.keyboard('{ArrowRight}')
  expect(document.activeElement).toBe(tab(/^usage$/i))
  expect(tab(/^usage$/i).getAttribute('aria-selected')).toBe('true')
  expect(screen.getByRole('button', { name: /^in period$/i })).toBeTruthy()
  await user.keyboard('{ArrowRight}{ArrowRight}')
  expect(document.activeElement).toBe(tab(/^photos and documents$/i))
  expect(screen.getByText('Documents stub')).toBeTruthy()
  await user.keyboard('{ArrowRight}')
  expect(document.activeElement).toBe(maintenance)
})

it('adds the measurements tab only when measurements are provided', () => {
  respond()
  show('', { renderMeasurements: () => <p>Measurements stub</p> })
  expect(tab(/^measurements$/i)).toBeTruthy()
})

it('closes the detail from the keyboard and offers a retry while it is unavailable', async () => {
  const onClose = vi.fn()
  const refetch = vi.fn()
  hooks.workshop.mockReturnValue({ data: undefined, isError: true, refetch })
  hooks.pages.mockReturnValue(success(view()))
  const user = userEvent.setup()
  show('', { onClose })
  const back = screen.getByRole('button', { name: /back to parts/i })
  back.focus()
  await user.keyboard('{Enter}')
  expect(onClose).toHaveBeenCalledOnce()
  await user.click(screen.getByRole('button', { name: /try again/i }))
  expect(refetch).toHaveBeenCalledOnce()
})

it('announces loading instead of an empty detail', () => {
  hooks.pages.mockReturnValue({})
  hooks.workshop.mockReturnValue({ data: undefined, isError: false })
  show()
  expect(screen.getByRole('status').textContent).toMatch(/loading parts/i)
})

it('keeps rotation available separately and opens unassigned work when it is the only reminder', async () => {
  respond()
  const onChange = vi.fn()
  const onOpen = vi.fn()
  const user = userEvent.setup()
  show('', {
    onChange,
    maintenance: { tasks: [{ id: 'group', label: 'Rotate chains', state: 'due', kind: 'rotation', onOpen }] },
  })
  await user.click(screen.getByRole('button', { name: 'Rotate chains' }))
  expect(onOpen).toHaveBeenCalledOnce()
  await user.click(screen.getByRole('button', { name: /^log maintenance$/i }))
  expect(onChange).toHaveBeenCalledExactlyOnceWith('service', tire, undefined)
})

it('gets the service action by keyboard, choosing the task explicitly when there are several', async () => {
  respond()
  const onChange = vi.fn()
  const user = userEvent.setup()
  const maintenance: WorkshopPartMaintenance = {
    tasks: [
      { id: 'check', label: 'Inspect tread', state: 'overdue', kind: 'maintenance' },
      { id: 'replace', label: 'Replace tire', state: 'upcoming', kind: 'maintenance' },
      { id: 'tread', label: 'Tread depth', state: 'measurement', kind: 'measurement' },
      { id: 'group', label: 'Rotate chains', state: 'due', kind: 'rotation' },
    ],
  }
  show('', { onChange, maintenance })
  const service = screen.getByRole('button', { name: /^log maintenance$/i })
  service.focus()
  await user.keyboard('{Enter}')
  const menu = await screen.findByRole('menu')
  expect(
    within(menu)
      .getAllByRole('menuitem')
      .map(item => item.textContent),
  ).toEqual(['Inspect tread', 'Replace tire'])
  await user.keyboard('{ArrowDown}{Enter}')
  expect(onChange).toHaveBeenCalledExactlyOnceWith(
    'service',
    expect.objectContaining({ name: 'Front tire' }),
    'replace',
  )
})

it('offers the single open task directly and keeps the other actions in the labelled more menu', async () => {
  respond()
  const onChange = vi.fn()
  const user = userEvent.setup()
  show('', {
    onChange,
    maintenance: { tasks: [{ id: 'check', label: 'Inspect tread', state: 'due', kind: 'maintenance' }] },
  })
  await user.click(screen.getByRole('button', { name: /^log maintenance$/i }))
  expect(onChange).toHaveBeenLastCalledWith('service', expect.objectContaining({ name: 'Front tire' }), 'check')
  const more = screen.getByRole('button', { name: 'More actions for Front tire' })
  more.focus()
  await user.keyboard('{Enter}')
  const menu = await screen.findByRole('menu')
  expect(
    within(menu)
      .getAllByRole('menuitem')
      .map(item => item.textContent),
  ).toEqual(['Plan maintenance', 'Transfer', 'Put in storage', 'Retire', 'Edit'])
  await user.keyboard('{ArrowDown}{Enter}')
  expect(onChange).toHaveBeenLastCalledWith('transfer', expect.objectContaining({ name: 'Front tire' }))
  await user.keyboard('{Escape}')
})

it('keeps the swap button in place so focus returns to it when the swap dialog is closed', async () => {
  respond()
  function Page() {
    const [open, setOpen] = useState(false)
    return (
      <>
        <Harness props={{ onChange: intent => intent === 'swap' && setOpen(true) }} />
        {open && (
          <ModalShell onClose={() => setOpen(false)} ariaLabel="Swap">
            <button type="button" onClick={() => setOpen(false)}>
              Cancel
            </button>
          </ModalShell>
        )}
      </>
    )
  }
  const user = userEvent.setup()
  render(
    <MemoryRouter>
      <Page />
    </MemoryRouter>,
  )
  const swap = screen.getByRole('button', { name: /^swap$/i })
  swap.focus()
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog')
  expect(dialog.contains(document.activeElement)).toBe(true)
  await user.keyboard('{Escape}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(document.activeElement).toBe(swap)
})

it('shows initial and refilled volume of a part with a fill', async () => {
  const filled: WorkshopRow = {
    ...tire,
    fill: {
      initialMl: 90,
      refilledMl: 35,
      lastRefill: { at: day('2026-04-01'), volumeMl: 35 } as NonNullable<WorkshopRow['fill']>['lastRefill'],
    },
  }
  respond(filled)
  show()
  expect(screen.getByText('90 mL')).toBeTruthy()
  expect(screen.getAllByText('35 mL').length).toBeGreaterThan(0)
})

it('says since when the current fill is in and how often it was refilled since', async () => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-12-19T12:00:00Z'))
  try {
    const lastRefill = { at: day('2026-10-02'), volumeMl: 30 } as NonNullable<WorkshopRow['fill']>['lastRefill']
    respond({ ...tire, fill: { initialMl: 90, refilledMl: 60, lastRefill, since: '2025-11-03', refillCount: 2 } })
    show()
    expect(screen.getByText('Filled since Nov 3, 2025 (1 year 1 month ago) · 2 refills since')).toBeTruthy()
    // The last refill stays visible next to the line.
    expect(screen.getByText('Last refill').nextElementSibling?.textContent).toContain('30 mL')
    cleanup()
    respond({ ...tire, fill: { initialMl: 90, refilledMl: 0, since: '2026-12-19', refillCount: 0 } })
    show()
    expect(screen.getByText('Filled since Dec 19, 2026 (today) · not refilled since')).toBeTruthy()
    cleanup()
    // A taken-over fill without a known fill date still counts its refills.
    respond({ ...tire, fill: { refilledMl: 30, lastRefill, refillCount: 1 } })
    show()
    expect(screen.getByText('Fill date unknown · 1 refill')).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

it('names brand, model and model year and shows trade item numbers and links', async () => {
  const identity = {
    name: tire.name,
    typeKey: tire.typeKey,
    brand: 'Synthetic',
    model: 'Trail 2.4',
    attributes: { gtin: '4006381333931', manufacturer_part_number: 'TR-24', model_year: 2025 },
    links: [{ url: 'https://shop.example/tires/trail', label: 'Shop' }, { url: 'javascript:alert(1)' }],
    notes: 'Bought as a spare',
    purchasedAt: '2026-01-23',
    definition: { target: tire.target, typeKey: tire.typeKey },
  }
  respond({ ...tire, identity } as WorkshopRow)
  const user = userEvent.setup()
  show()
  expect(screen.getByText(/Synthetic Trail 2\.4 \(2025\)/)).toBeTruthy()
  await user.click(tab(/^usage$/i))
  expect(screen.getByText('EAN/GTIN').nextElementSibling?.textContent).toBe('4006381333931')
  expect(screen.getByText('Manufacturer part number').nextElementSibling?.textContent).toBe('TR-24')
  const link = screen.getByRole('link', { name: /Shop/ })
  expect(link.getAttribute('href')).toBe('https://shop.example/tires/trail')
  expect(link.getAttribute('rel')).toBe('noopener noreferrer')
  expect(screen.getByText('javascript:alert(1)').closest('a')).toBeNull()
  await user.click(tab(/^photos and documents$/i))
  expect(screen.getByText('Purchased on Jan 23, 2026')).toBeTruthy()
})

it('keeps the notes and links of a part in view on every tab', async () => {
  // The shape the server sends: notes only in the identity, links in both places, a null top-level note.
  const links = [{ url: 'https://example.test/tyre', label: 'Tyre page' }]
  respond({
    ...tire,
    notes: null,
    links,
    identity: {
      name: tire.name,
      typeKey: tire.typeKey,
      notes: 'Synthetic tyre note',
      links,
      purchasedAt: '2026-08-21',
      definition: { target: tire.target, typeKey: tire.typeKey },
    },
  } as unknown as WorkshopRow)
  const user = userEvent.setup()
  show()
  for (const name of [/^maintenance$/i, /^usage$/i, /^history$/i, /^photos and documents$/i]) {
    await user.click(tab(name))
    expect(screen.getByText('Synthetic tyre note')).toBeTruthy()
    expect(screen.getByRole('link', { name: /Tyre page/ }).getAttribute('href')).toBe('https://example.test/tyre')
  }
})

it('marks the initial volume of a taken-over fill as unknown', async () => {
  const taken: WorkshopRow = { ...tire, fill: { refilledMl: 0 } }
  respond(taken)
  show()
  expect(screen.getByText('Initial fill').nextElementSibling?.textContent).toBe('Unknown')
})

it('keeps interval figures, capped progress and the state wording readable without colour', async () => {
  const create = vi.fn()
  const open = vi.fn()
  const user = userEvent.setup()
  const { rerender } = render(
    <PartMaintenance
      onCreate={create}
      value={{
        tasks: [
          {
            id: 'a',
            label: 'Replace tire',
            state: 'overdue',
            interval: 'every 500 km',
            detail: '20 km overdue',
            ratio: 1.4,
          },
          { id: 'b', label: 'Inspect tread', state: 'warning', interval: 'every 30 h', ratio: 0.9, onOpen: open },
          { id: 'c', label: 'Tread depth', state: 'measurement' },
          { id: 'd', label: 'Check pressure', state: 'unknown', ratio: Number.NaN },
        ],
      }}
    />,
  )
  expect(screen.getByText('20 km overdue')).toBeTruthy()
  expect(screen.getByText('· every 500 km')).toBeTruthy()
  expect(screen.getByText('Due soon')).toBeTruthy()
  expect(screen.getByText('Measurement warning')).toBeTruthy()
  expect(screen.getByText('Unknown status')).toBeTruthy()
  const bars = screen.getAllByRole('progressbar')
  expect(bars.map(bar => bar.getAttribute('aria-label'))).toEqual(['Replace tire', 'Inspect tread'])
  expect(bars[0].getAttribute('aria-valuenow')).toBe('100')
  expect((bars[0].firstElementChild as HTMLElement).style.width).toBe('100%')
  expect(bars[0].getAttribute('aria-valuetext')).toMatch(/Overdue/)
  expect(bars[1].getAttribute('aria-valuenow')).toBe('90')
  await user.click(screen.getByRole('button', { name: 'Inspect tread' }))
  expect(open).toHaveBeenCalledOnce()
  expect(screen.queryByText(/no regular maintenance planned/i)).toBeNull()

  rerender(<PartMaintenance heading onCreate={create} value={{ tasks: [], hasRecurring: false }} />)
  expect(screen.getByText(/no regular maintenance planned/i)).toBeTruthy()
  screen.getByRole('button', { name: /plan maintenance/i }).focus()
  await user.keyboard('{Enter}')
  expect(create).toHaveBeenCalledOnce()

  rerender(<PartMaintenance heading value={{ tasks: [], hasRecurring: false }} />)
  expect(screen.getByText(/no regular maintenance planned/i)).toBeTruthy()
  expect(screen.queryByRole('button', { name: /plan maintenance/i })).toBeNull()
})

const tread = {
  id: 'tread-series',
  operationId: 'op-series',
  target: { kind: 'part', id: 'tire' },
  name: 'Tread depth',
  key: 'tread',
  unit: 'mm',
  direction: 'decreasing' as const,
  limit: 2,
}
const inspect = {
  id: 'check',
  target: { kind: 'part', id: 'tire' },
  name: 'Inspect tread',
  start: mountedFirst,
  zone: 'UTC',
  conditions: [{ metric: 'distance_m' as const, limit: 500000 }],
}
const cared: WorkshopRow = {
  ...tire,
  care: {
    tasks: null,
    forecasts: null,
    definitions: [inspect],
    series: [tread],
    measurements: [
      {
        ...tread,
        latest: { id: 'p2', seriesId: tread.id, at: day('2026-05-20'), order: 2, value: 2.3 },
        warning: false,
      },
    ],
  },
}
const readings = [
  { id: 'p1', seriesId: tread.id, at: day('2026-04-01'), order: 1, value: 3.8, operationId: 'o1', target: tire.target },
  { id: 'p2', seriesId: tread.id, at: day('2026-05-20'), order: 2, value: 2.3, operationId: 'o2', target: tire.target },
]

it('records and edits each interval and measurement from links below its bar', async () => {
  respond(cared)
  const onChange = vi.fn()
  const onCare = vi.fn()
  const user = userEvent.setup()
  show('', {
    onChange,
    onCare,
    maintenance: {
      tasks: [
        { id: 'check', label: 'Inspect tread', state: 'due', kind: 'maintenance', ratio: 1 },
        { id: 'tread-series', label: 'Tread depth', state: 'measurement', kind: 'measurement' },
        { id: 'chains', label: 'Rotation', state: 'upcoming', kind: 'rotation' },
      ],
    },
  })
  expect(screen.getByRole('heading', { name: 'Maintenance plan' })).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Log maintenance for Inspect tread' }))
  expect(onChange).toHaveBeenLastCalledWith('service', expect.objectContaining({ name: 'Front tire' }), 'check')
  await user.click(screen.getByRole('button', { name: 'Edit Inspect tread' }))
  expect(onCare).toHaveBeenLastCalledWith({ kind: 'task', target: tire.target, task: inspect })
  await user.click(screen.getByRole('button', { name: 'Record a reading for Tread depth' }))
  expect(onCare).toHaveBeenLastCalledWith({ kind: 'point', target: tire.target, seriesId: 'tread-series' })
  await user.click(screen.getByRole('button', { name: 'Edit Tread depth' }))
  expect(onCare).toHaveBeenLastCalledWith({ kind: 'series', target: tire.target, series: tread })
  // A rotation is managed with its group, not from the part.
  expect(screen.queryByRole('button', { name: 'Edit Rotation' })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Plan maintenance' }))
  expect(onChange).toHaveBeenLastCalledWith('interval', expect.objectContaining({ name: 'Front tire' }))
})

it('summarises the latest reading and the total usage, and opens all readings', async () => {
  respond(cared)
  const user = userEvent.setup()
  show('', { renderMeasurements: () => <p>Measurements stub</p> })
  expect(screen.getByRole('heading', { name: 'Latest reading' })).toBeTruthy()
  expect(screen.getByText('2.3 mm')).toBeTruthy()
  expect(screen.getByRole('heading', { name: 'Total usage' })).toBeTruthy()
  expect(screen.getByText('60.0 km')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Show all' }))
  expect(tab(/^measurements$/i).getAttribute('aria-selected')).toBe('true')
  expect(screen.getByText('Measurements stub')).toBeTruthy()
})

it('charts each measurement series with its limit and edits single readings', async () => {
  const { PartMeasurements } = await import('./PartMeasurements')
  hooks.pages.mockReturnValue(success(view({ section: 'points', points: readings })))
  const onEdit = vi.fn()
  const user = userEvent.setup()
  render(<PartMeasurements row={cared} zone="UTC" onEdit={onEdit} />)
  expect(hooks.pages).toHaveBeenCalledWith(
    expect.objectContaining({ view: 'part', part: 'tire', section: 'points' }),
    true,
  )
  expect(screen.getByRole('img', { name: 'Trend of Tread depth' })).toBeTruthy()
  expect(screen.getByText('Warning at 2 mm or below')).toBeTruthy()
  const values = screen.getAllByRole('listitem').map(item => item.textContent)
  expect(values).toEqual([expect.stringContaining('2.3 mm'), expect.stringContaining('3.8 mm')])
  await user.click(screen.getByRole('button', { name: /Edit reading from Apr 1, 2026/ }))
  expect(onEdit).toHaveBeenLastCalledWith({ kind: 'point', point: readings[0], target: tire.target })
  await user.click(screen.getByRole('button', { name: /^record reading$/i }))
  expect(onEdit).toHaveBeenLastCalledWith({ kind: 'point', seriesId: 'tread-series', target: tire.target })
  await user.click(screen.getByRole('button', { name: 'New series' }))
  expect(onEdit).toHaveBeenLastCalledWith({ kind: 'series', target: tire.target })
})

it('lists usage per equipment, technical fields and the assembly setting with a link to its part', async () => {
  const wheel: WorkshopRow = {
    ...tire,
    target: { kind: 'part', id: 'wheel' },
    name: 'Front wheel',
    typeKey: 'bike.wheel',
    identity: {
      name: 'Front wheel',
      typeKey: 'bike.wheel',
      definition: {
        target: { kind: 'part', id: 'wheel' },
        typeKey: 'bike.wheel',
        options: { 'bike.tire_setup': 'tubeless' },
        template: {
          key: 'wheel',
          labels: { en: 'Wheel' },
          slots: [
            {
              key: 'tube',
              componentType: 'bike.tube',
              alternative: 'inflation',
              when: [{ ref: 'bike.tire_setup', values: ['clincher_tube'] }],
            },
            {
              key: 'sealant',
              componentType: 'bike.tubeless_sealant',
              alternative: 'inflation',
              when: [{ ref: 'bike.tire_setup', values: ['tubeless'] }],
            },
          ],
        },
      },
      fields: {
        'bike.tire_setup': {
          key: 'bike.tire_setup',
          labelDe: 'Reifenaufbau',
          labels: { en: 'Tire setup' },
          valueType: 'enum',
          optionSetKey: 'setups',
        },
      },
      optionSets: {
        setups: { key: 'setups', options: [{ key: 'tubeless', labelDe: 'Tubeless', labels: { en: 'Tubeless' } }] },
      },
    } as unknown as WorkshopRow['identity'],
  }
  const child: WorkshopRow = {
    ...tire,
    today: { ...tire.today, parentId: 'wheel' },
    identity: {
      name: 'Front tire',
      typeKey: 'bike.tire',
      attributes: { casing: 'double' },
      freeFields: [{ key: 'f1', label: 'Compound', value: 'soft' }],
      definition: { target: tire.target, typeKey: 'bike.tire' },
      fields: { casing: { key: 'casing', labelDe: 'Karkasse', labels: { en: 'Casing' }, valueType: 'string' } },
    } as unknown as WorkshopRow['identity'],
  }
  const sealant: WorkshopRow = {
    ...tire,
    target: { kind: 'part', id: 'sealant' },
    name: 'Sealant front',
    today: { ...tire.today, parentId: 'wheel', slot: 'sealant' },
    at: { ...tire.at, parentId: 'wheel', slot: 'sealant' },
  }
  respond(child)
  hooks.workshop.mockImplementation((request: WorkshopQuery) => ({
    data: view({ part: request.part === 'wheel' ? wheel : child }),
    isError: false,
  }))
  const onSelectPart = vi.fn()
  const onChange = vi.fn()
  const user = userEvent.setup()
  show('', { onSelectPart, onChange, parts: [child, sealant] })
  expect(hooks.workshop).toHaveBeenCalledWith(expect.objectContaining({ view: 'part', part: 'wheel' }), true)
  await user.click(tab(/^usage$/i))
  expect(hooks.pages).toHaveBeenCalledWith(expect.objectContaining({ part: 'tire', section: 'intervals' }), true)
  const perEquipment = screen.getByRole('heading', { name: 'Usage per equipment' }).closest('section') as HTMLElement
  expect(within(perEquipment).getByText('First bicycle')).toBeTruthy()
  expect(within(perEquipment).getByText('Second bicycle')).toBeTruthy()
  expect(screen.getByText('Casing')).toBeTruthy()
  expect(screen.getByText('double')).toBeTruthy()
  expect(screen.getByText('Compound')).toBeTruthy()
  expect(screen.getByText('Tire setup')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Tubeless: open Sealant front' }))
  expect(onSelectPart).toHaveBeenCalledWith('sealant')
  await user.click(screen.getByRole('button', { name: 'Edit master data' }))
  expect(onChange).toHaveBeenLastCalledWith('edit', expect.objectContaining({ name: 'Front tire' }))
})

it('marks usage per equipment that is only proven in part, or estimated', async () => {
  const later = { ...sections[0], start: mountedSecond, end: undefined }
  const partly = { ...counter(9000), minimum: 8000, certainty: 'minimum' as const }
  const estimate = { ...counter(20000), certainty: 'estimate' as const }
  respond()
  hooks.pages.mockReturnValue(
    success(
      view({
        intervals: [
          sections[0],
          { ...later, totals: { distance_m: partly } },
          { ...sections[1], totals: { distance_m: estimate } },
        ],
      }),
    ),
  )
  const user = userEvent.setup()
  show()
  await user.click(tab(/^usage$/i))
  const perEquipment = screen.getByRole('heading', { name: 'Usage per equipment' }).closest('section') as HTMLElement
  expect(within(perEquipment).getByText(/^≥ 38\.0 km/)).toBeTruthy()
  expect(within(perEquipment).getByText(/^≈ 20\.0 km/)).toBeTruthy()
})

it('marks the usage on an equipment as a minimum when a counter reading leaves the time open', async () => {
  const [first, second] = sections
  const lower: WorkshopCounter = { ...counter(30000), complete: false, certainty: 'minimum', historyGap: true }
  respond(tire, [{ ...first, totals: { ...first.totals, distance_m: lower } }, second])
  const user = userEvent.setup()
  show()
  await user.click(tab(/^usage$/i))
  const perEquipment = screen.getByRole('heading', { name: 'Usage per equipment' }).closest('section') as HTMLElement
  expect(within(perEquipment).getByText('First bicycle').closest('li')).toHaveTextContent(/≥ 30(\.0)? km/)
  expect(within(perEquipment).getByText('Second bicycle').closest('li')).not.toHaveTextContent('≥')
})

it('lists the parts of an assembly and attaches or adds parts to it', async () => {
  const wheel: WorkshopRow = {
    ...tire,
    target: { kind: 'part', id: 'wheel' },
    name: 'Front wheel',
    identity: {
      name: 'Front wheel',
      typeKey: 'bike.wheel',
      definition: {
        target: { kind: 'part', id: 'wheel' },
        typeKey: 'bike.wheel',
        template: { key: 'wheel', labels: { en: 'Wheel' }, slots: [{ key: 'tire', componentType: 'bike.tire' }] },
      },
    } as unknown as WorkshopRow['identity'],
  }
  const mountedTire: WorkshopRow = { ...tire, today: { ...tire.today, parentId: 'wheel' } }
  respond(wheel)
  const onChange = vi.fn()
  const onSelectPart = vi.fn()
  const user = userEvent.setup()
  show('', { onChange, onSelectPart, parts: [mountedTire, wheel] })
  const assembly = screen.getByRole('region', { name: 'Assembly' })
  await user.click(within(assembly).getByRole('button', { name: 'Front tire' }))
  expect(onSelectPart).toHaveBeenCalledWith('tire')
  await user.click(within(assembly).getByRole('button', { name: 'Attach from stock' }))
  expect(onChange).toHaveBeenLastCalledWith('attach', expect.objectContaining({ name: 'Front wheel' }))
  await user.click(within(assembly).getByRole('button', { name: 'Add a new part' }))
  expect(onChange).toHaveBeenLastCalledWith('create', expect.objectContaining({ name: 'Front wheel' }))
})

it('offers detaching from a stored assembly and bringing a retired part back to storage', async () => {
  const user = userEvent.setup()
  const items = async () => {
    await user.click(screen.getByRole('button', { name: 'More actions for Front tire' }))
    const names = within(await screen.findByRole('menu'))
      .getAllByRole('menuitem')
      .map(item => item.textContent)
    await user.keyboard('{Escape}')
    return names
  }
  const stored = { state: 'stored' as const, parentId: 'spare-wheel', free: false, active: false, reminders: true }
  respond({ ...tire, today: stored, at: stored })
  const { unmount } = show('', { onChange: vi.fn() })
  expect(await items()).toContain('Detach from stored part')
  unmount()
  const retired = { state: 'retired' as const, free: true, active: false, reminders: false }
  respond({ ...tire, today: retired, at: retired })
  const { unmount: unmountRetired } = show('', { onChange: vi.fn() })
  expect(screen.queryByRole('button', { name: /^swap$/i })).toBeNull()
  expect(screen.queryByRole('button', { name: /^log maintenance$/i })).toBeNull()
  expect(screen.queryByRole('button', { name: /^plan maintenance$/i })).toBeNull()
  expect(await items()).toEqual(['Back to storage', 'Edit'])
  unmountRetired()
  const consumed = { state: 'consumed' as const, free: true, active: false, reminders: false }
  respond({ ...tire, today: consumed, at: consumed })
  show('', { onChange: vi.fn() })
  expect(screen.queryByRole('button', { name: /^swap$/i })).toBeNull()
  expect(screen.queryByRole('button', { name: /^log maintenance$/i })).toBeNull()
  expect(await items()).toEqual(['Edit'])
})

it('specifies the side of a shifter fitted to a stored assembly without a bicycle', async () => {
  const where: WorkshopLocation = {
    state: 'stored',
    parentId: 'old-assembly',
    slot: 'old-handle',
    directSince: mountedFirst,
    free: false,
    active: false,
    reminders: true,
  }
  const shifter = { ...tire, name: 'Trigger shifter', typeKey: 'bike.trigger', today: where, at: where }
  respond(shifter, [])
  show('', { onChange: vi.fn() })
  const user = userEvent.setup()
  await user.click(tab(/^history$/i))
  await user.click(screen.getByRole('button', { name: 'Add side' }))
  const form = within(screen.getByRole('dialog'))
  await user.selectOptions(form.getByRole('combobox'), 'shift_lever_left')
  await user.click(form.getByRole('checkbox'))
  await user.click(form.getByRole('button', { name: 'Review changes' }))
  expect(hooks.start).toHaveBeenLastCalledWith(
    [
      {
        kind: 'mounting',
        target: shifter.target,
        at: mountedFirst,
        data: {
          mounting: {
            start: mountedFirst,
            parentId: where.parentId,
            slot: where.slot,
            bikePosition: 'shift_lever_left',
            positionReason: 'precision',
          },
        },
      },
    ],
    expect.any(Function),
    view().revision,
  )
})

it('mounts a free part as its main action and offers no storage for it', async () => {
  for (const state of ['stored', 'new', 'unknown'] as const) {
    const free = { state, free: true, active: false, reminders: true }
    respond({ ...tire, today: free, at: free })
    const onChange = vi.fn()
    const user = userEvent.setup()
    const { unmount } = show('', { onChange })
    expect(screen.queryByRole('button', { name: /^swap$/i })).toBeNull()
    const mount = screen.getByRole('button', { name: /^mount$/i })
    expect(mount.className).toContain('bg-accent-DEFAULT')
    expect(screen.getByRole('button', { name: /^log maintenance$/i }).className).not.toContain('bg-accent-DEFAULT')
    await user.click(mount)
    expect(onChange).toHaveBeenLastCalledWith('mount', expect.objectContaining({ name: 'Front tire' }))
    await user.click(screen.getByRole('button', { name: 'More actions for Front tire' }))
    expect(
      within(await screen.findByRole('menu'))
        .getAllByRole('menuitem')
        .map(item => item.textContent),
    ).toEqual(['Plan maintenance', 'Retire', 'Edit'])
    await user.keyboard('{Escape}')
    unmount()
  }
})

it('offers topping up, replacing and switching the setup of a fill once each', async () => {
  const { alternativeTypes } = await import('./PartWork')
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  const wheel: WorkshopRow = {
    ...tire,
    target: { kind: 'part', id: 'wheel' },
    name: 'Front wheel',
    identity: {
      name: 'Front wheel',
      typeKey: 'bike.wheel',
      definition: {
        target: { kind: 'part', id: 'wheel' },
        typeKey: 'bike.wheel',
        template: labelled(gearSchema.templates?.find(template => template.key === 'bike.wheel')),
      },
    } as unknown as WorkshopRow['identity'],
  }
  // The sealant sits on the wheel's own position, named by the wheel's layout and not by the equipment's.
  const where = { ...tire.today, parentId: 'wheel', slot: 'sealant', position: 'sealant_rear' }
  const sealant: WorkshopRow = {
    ...tire,
    target: { kind: 'part', id: 'sealant' },
    name: 'Sealant',
    typeKey: 'bike.tubeless_sealant',
    today: where,
    at: where,
    identity: {
      name: 'Sealant',
      typeKey: 'bike.tubeless_sealant',
      labels: { en: 'Tubeless sealant' },
      definition: {
        target: { kind: 'part', id: 'sealant' },
        typeKey: 'bike.tubeless_sealant',
        defaults: { behavior: 'fill' },
      },
    } as unknown as WorkshopRow['identity'],
    fill: { initialMl: 90, refilledMl: 30, lastRefill: { at: day('2026-04-01'), volumeMl: 30 } as never },
  }
  expect(alternativeTypes(gearSchema, sealant, wheel, 'sealant').map(type => type.key)).toEqual(['bike.tube'])
  expect(alternativeTypes(gearSchema, sealant, wheel, 'tire')).toEqual([])

  respond(sealant)
  hooks.workshop.mockImplementation((request: WorkshopQuery) => ({
    data: view({ part: request.part === 'wheel' ? wheel : sealant }),
    isError: false,
  }))
  const onChange = vi.fn()
  const user = userEvent.setup()
  show('', { onChange })
  const work = screen.getByRole('region', { name: 'Work on the assembly' })
  expect(within(work).getByText('Front wheel · Sealant')).toBeTruthy()
  expect(status()).toBe('Mounted · Front wheel · Sealant')
  expect(within(work).getByText(/Last refilled · 30 mL/)).toBeTruthy()
  // The work card names the last refill; the fill figures below do not repeat it.
  expect(screen.queryByText('Last refill')).toBeNull()
  await user.click(within(work).getByRole('button', { name: 'Top up Tubeless sealant' }))
  expect(onChange).toHaveBeenLastCalledWith('work', expect.objectContaining({ name: 'Sealant' }))
  // Renewing replaces the fill: the old one is used up, its history stays.
  await user.click(within(work).getByRole('button', { name: 'Replace fill' }))
  expect(onChange).toHaveBeenLastCalledWith('swap', expect.objectContaining({ name: 'Sealant' }))
  expect(screen.queryByRole('button', { name: 'Swap' })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'More actions for Sealant' }))
  expect(screen.getAllByRole('menuitem').map(item => item.textContent)).toEqual(['Plan maintenance', 'Edit'])
})

it('shows the reminders of a part that left the list it was opened from', () => {
  const stored: WorkshopRow = {
    ...cared,
    today: { ...tire.today, state: 'stored', gearId: undefined, position: undefined, slot: undefined, free: true },
    care: {
      ...cared.care!,
      measurements: [],
      tasks: [
        {
          id: 'check',
          target: tire.target,
          oneOff: false,
          since: mountedFirst,
          state: 'overdue',
          primary: 0,
          conditions: [{ metric: 'elapsed_days', limit: 30, minimum: 80, maximum: 80, complete: true }],
        },
      ] as never,
    },
  }
  respond(stored)
  // The list held the part while it was mounted; after the swap it brings no maintenance along.
  show('', { maintenance: undefined })
  expect(screen.getByText('Inspect tread')).toBeTruthy()
  expect(screen.getByText(/50 days over/i)).toBeTruthy()
})

it('shows the age of a tire and the date it counts from', () => {
  respond({ ...tire, age: { since: '2020-03-01', basis: 'firstMount' } })
  show()
  expect(screen.getByText(/^Age: \d+ years( \d+ months?)? · first mounted on Mar 1, 2020$/)).toBeTruthy()
})
