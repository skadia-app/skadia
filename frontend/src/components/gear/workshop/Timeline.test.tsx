import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type {
  WorkshopCounter,
  WorkshopInterval,
  WorkshopMetric,
  WorkshopQuery,
  WorkshopRow,
  WorkshopTotals,
  WorkshopView,
} from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { Timeline } from './Timeline'

const hooks = vi.hoisted(() => ({ pages: vi.fn() }))
vi.mock('@/api/workshop', () => ({ useWorkshopPages: hooks.pages }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'synthetic-owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

const day = (value: string) => `${value}T00:00:00Z`
const rangeStart = day('2026-01-15')
const rangeEnd = day('2026-04-16')
const asOf = day('2026-03-01')
const rangeDays = 91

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

function part(id: string, name: string, number: number): WorkshopRow {
  const location = { state: 'mounted', gearId: 'bike', free: false, active: true, reminders: true } as const
  return {
    target: { kind: 'part', id },
    name,
    number,
    typeKey: 'bike.tire',
    review: 'none',
    today: location,
    at: location,
    totals: {},
    lifetime: {},
  }
}

const tireA = part('tire-a', 'Tire A', 12)
const tireB = part('tire-b', 'Tire B', 27)

function interval(overrides: Partial<WorkshopInterval> & Pick<WorkshopInterval, 'partId' | 'start'>): WorkshopInterval {
  return {
    gearId: 'bike',
    position: 'front',
    visible: { start: overrides.start, end: overrides.end },
    continuesBefore: false,
    continuesAfter: false,
    atAsOf: false,
    totals: totals({ distance_m: 30000, moving_time_s: 5400, activity_count: 1 }),
    ...overrides,
  }
}

// Tire A is mounted in January and April, tire B in February and March.
const january = interval({
  partId: 'tire-a',
  start: day('2026-01-01'),
  end: day('2026-02-01'),
  visible: { start: rangeStart, end: day('2026-02-01') },
  continuesBefore: true,
})
const middle = interval({
  partId: 'tire-b',
  start: day('2026-02-01'),
  end: day('2026-04-01'),
  position: 'rear',
  atAsOf: true,
})
const april = interval({
  partId: 'tire-a',
  start: day('2026-04-01'),
  end: day('2026-05-01'),
  visible: { start: day('2026-04-01'), end: day('2026-04-15') },
  continuesAfter: true,
})

const counts = {
  events: 0,
  points: 0,
  notices: 0,
  items: 2,
  intervals: 3,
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
    view: 'history',
    activated: true,
    now: day('2026-06-01'),
    zone: 'UTC',
    asOf,
    range: { start: rangeStart, end: rangeEnd },
    mount: 'period',
    section: 'intervals',
    items: [tireA, tireB],
    positions: ['front', 'rear'],
    operations: [],
    intervals: [january, april, middle],
    evidence: [],
    proposals: [],
    conflicts: [],
    legacyConflicts: [],
    counts,
    ...overrides,
  }
}

const query: WorkshopQuery = { gear: 'bike', from: '2026-01-15', through: '2026-04-15', asOf: '2026-03-01' }

function evidencePage(count: number): WorkshopView {
  return view({
    section: 'evidence',
    evidence: Array.from({ length: count }, (_, index) => ({
      target: { kind: 'part', id: 'tire-a' },
      gearId: 'bike',
      activityId: `ride-${index}`,
      sessionId: `session-${index}`,
      startedAt: day(`2026-04-0${index + 1}`),
      suppressed: false,
      provisional: false,
      readings: { distance_m: { value: 30000, source: 'recorded' } },
    })),
    counts: { ...counts, evidence: count },
  })
}

const success = (page: WorkshopView) => ({
  data: { pages: [page] },
  isSuccess: true,
  isPending: false,
  isFetching: false,
  hasNextPage: false,
})

function respond(page = view()) {
  hooks.pages.mockImplementation((request: WorkshopQuery) => {
    if (request.section === 'evidence') return success(evidencePage(request.through ? 2 : 5))
    return success(page)
  })
}

function show(props: Partial<Parameters<typeof Timeline>[0]> = {}) {
  return render(
    <MemoryRouter>
      <Timeline
        query={query}
        equipmentNames={new Map([['bike', 'Trail bike']])}
        positionLabel={position => (position === 'front' ? 'Front' : 'Rear')}
        {...props}
      />
    </MemoryRouter>,
  )
}

const allBars = () => screen.getAllByRole('button', { name: /^Tire [AB] #\d+ · / })
const markers = () => Array.from(document.querySelectorAll<HTMLElement>('span[aria-hidden="true"].border-dashed'))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

afterEach(() => {
  hooks.pages.mockReset()
})

it('draws one bar per mounting section, clipped to the selected range, so a twice-mounted tire has two bars', () => {
  respond()
  show()
  expect(allBars()).toHaveLength(3)
  expect(screen.getAllByText(/^Tire [AB] #\d+$/).map(node => node.textContent)).toEqual(['Tire A #12', 'Tire B #27'])
  const first = screen.getByRole('button', { name: /Tire A #12 · Jan 1, 2026 to Feb 1, 2026/ })
  const second = screen.getByRole('button', { name: /Tire A #12 · Apr 1, 2026 to May 1, 2026/ })
  const tireBBar = screen.getByRole('button', { name: /Tire B #27 · Feb 1, 2026 to Apr 1, 2026 · Trail bike · Rear/ })
  // The January bar starts at the left edge although the section began before the range.
  expect(first.style.insetInlineStart).toBe('0%')
  expect(parseFloat(first.style.width)).toBeCloseTo((100 * 17) / rangeDays, 3)
  // The April bar ends on 15 April, not on 1 May.
  expect(parseFloat(second.style.insetInlineStart)).toBeCloseTo((100 * 76) / rangeDays, 3)
  expect(parseFloat(second.style.width)).toBeCloseTo((100 * 14) / rangeDays, 3)
  expect(parseFloat(tireBBar.style.insetInlineStart)).toBeCloseTo((100 * 17) / rangeDays, 3)
  // Sections extending past an edge carry an arrow marker instead of a hard end.
  expect(first.querySelectorAll('svg')).toHaveLength(1)
  expect(second.querySelectorAll('svg')).toHaveLength(1)
  expect(tireBBar.querySelectorAll('svg')).toHaveLength(0)
  expect(screen.getByRole('heading', { name: /mounting timeline/i })).toBeTruthy()
})

it('marks the as-of date as a vertical line at its date position across all rows and highlights the section mounted then', () => {
  respond()
  show()
  const lines = markers()
  expect(lines).toHaveLength(2)
  for (const line of lines) expect(parseFloat(line.style.insetInlineStart)).toBeCloseTo((100 * 45) / rangeDays, 3)
  const [, , current] = allBars().map(bar => bar.className)
  expect(allBars().map(bar => bar.className.includes('bg-accent-DEFAULT/20'))).toEqual([false, false, true])
  expect(current).toContain('text-accent-DEFAULT')
})

it('omits the as-of line when the date lies outside the displayed range', () => {
  respond(view({ asOf: day('2026-05-20') }))
  show()
  expect(allBars()).toHaveLength(3)
  expect(markers()).toHaveLength(0)
})

it('keeps the equivalent list reachable without colour: dates, place and as-of state are text', async () => {
  respond()
  const user = userEvent.setup()
  show()
  await user.click(screen.getByRole('button', { name: /^list$/i }))
  const items = within(screen.getByRole('list')).getAllByRole('listitem')
  expect(items).toHaveLength(3)
  expect(items[0].textContent).toContain('Tire A #12 · Jan 1, 2026 to Feb 1, 2026')
  expect(items[0].textContent).toMatch(/Trail bike · Front/)
  expect(items[0].textContent).toMatch(/starts before the period/i)
  expect(items[1].textContent).toMatch(/continues after the period/i)
  expect(items[2].textContent).toMatch(/mounted at snapshot/i)
  expect(items[0].textContent).not.toMatch(/mounted at snapshot/i)
})

it('reaches every section bar with the tab key in reading order', async () => {
  respond()
  const user = userEvent.setup()
  show()
  await user.tab()
  expect(document.activeElement).toBe(screen.getByRole('button', { name: /^timeline$/i }))
  await user.tab()
  expect(document.activeElement).toBe(screen.getByRole('button', { name: /^list$/i }))
  for (const bar of allBars()) {
    await user.tab()
    expect(document.activeElement).toBe(bar)
  }
})

it('spans from the first section to today when no range is selected and lets an open section run to the right edge', () => {
  const open = interval({
    partId: 'tire-a',
    start: day('2026-04-01'),
    end: undefined,
    visible: { start: day('2026-04-01') },
  })
  respond(
    view({
      range: {},
      intervals: [{ ...january, visible: { start: day('2026-01-01'), end: day('2026-02-01') } }, open],
    }),
  )
  show({ query: { gear: 'bike' } })
  const [first, last] = allBars()
  expect(first.style.insetInlineStart).toBe('0%')
  const left = parseFloat(last.style.insetInlineStart)
  expect(left + parseFloat(last.style.width)).toBeCloseTo(100, 3)
  expect(left).toBeCloseTo((100 * 90) / 151, 3)
  expect(last.getAttribute('aria-label')).toMatch(/Apr 1, 2026 to ongoing/)
})

it('keeps a section that just began wide enough to see, within the edge of the chart', () => {
  const recent = interval({
    partId: 'tire-a',
    start: day('2026-05-31'),
    end: undefined,
    visible: { start: day('2026-05-31') },
  })
  const old = { ...january, start: day('2016-01-01'), visible: { start: day('2016-01-01'), end: day('2026-02-01') } }
  respond(view({ range: {}, intervals: [old, recent] }))
  show({ query: { gear: 'bike' } })
  const last = allBars().at(-1)!
  expect(last).toHaveClass('min-w-3')
  expect(last.style.insetInlineStart).toContain('100% - 0.75rem')
  // The faded edge covers only a part of so short a bar.
  expect(last.querySelector('[data-open=end]')).toHaveClass('max-w-1/4')
})

it('shows an empty state instead of a chart when the range has no mounted sections', () => {
  respond(view({ intervals: [], counts: { ...counts, intervals: 0 } }))
  show()
  expect(screen.getByText(/no confirmed mounting intervals/i)).toBeTruthy()
  expect(screen.queryByRole('button', { name: /^list$/i })).toBeNull()
})
