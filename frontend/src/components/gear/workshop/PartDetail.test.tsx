import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type {
  WorkshopCounter,
  WorkshopLocation,
  WorkshopMetric,
  WorkshopQuery,
  WorkshopRow,
  WorkshopTotals,
  WorkshopView,
} from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { PartDetail, type PartDetailProps } from './PartDetail'
import { useWorkshopSelection } from './selection'

const hooks = vi.hoisted(() => ({ workshop: vi.fn() }))
vi.mock('@/api/workshop', () => ({ useWorkshop: hooks.workshop }))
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

const equipmentNames = new Map([
  ['first-bike', 'First bicycle'],
  ['second-bike', 'Second bicycle'],
])

function respond(row: WorkshopRow = tire) {
  hooks.workshop.mockReturnValue({ data: view({ part: row }), isError: false })
}

function Harness({ props = {} }: { props?: Partial<PartDetailProps> }) {
  const selection = useWorkshopSelection('UTC', new Date(now))
  return (
    <PartDetail
      partId="tire"
      query={{ gear: 'first-bike' }}
      selection={selection}
      equipmentNames={equipmentNames}
      positionLabel={position => (position === 'front' ? 'Front' : 'Rear')}
      {...props}
    />
  )
}

function show(search = '', props: Partial<PartDetailProps> = {}) {
  return render(
    <MemoryRouter initialEntries={[`/gear${search}`]}>
      <Harness props={props} />
    </MemoryRouter>,
  )
}

const status = () => screen.getByText(/^(Mounted|New|Stored|Retired) ·/).textContent

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

afterEach(() => {
  hooks.workshop.mockReset()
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

it('closes the detail from the keyboard and offers a retry while it is unavailable', async () => {
  const onClose = vi.fn()
  const refetch = vi.fn()
  hooks.workshop.mockReturnValue({ data: undefined, isError: true, refetch })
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
  hooks.workshop.mockReturnValue({ data: undefined, isError: false })
  show()
  expect(screen.getByRole('status').textContent).toMatch(/loading parts/i)
})

it('shows the age of a tire and the date it counts from', () => {
  respond({ ...tire, age: { since: '2020-03-01', basis: 'firstMount' } })
  show()
  expect(screen.getByText(/^Age: \d+ years( \d+ months?)? · first mounted on Mar 1, 2020$/)).toBeTruthy()
})
