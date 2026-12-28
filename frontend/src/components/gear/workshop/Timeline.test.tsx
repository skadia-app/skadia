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
import { IntervalList } from './history/IntervalHistory'
import { Timeline } from './Timeline'
import { timelineLanes } from './timelineLanes'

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
const activityLinks = () =>
  screen.queryAllByRole('link').filter(link => link.getAttribute('href')?.startsWith('/activities/'))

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

it('selects a bar by keyboard and widens only the detail when the entire section is requested', async () => {
  respond()
  const onSnapshot = vi.fn()
  const user = userEvent.setup()
  show({ onSnapshot })
  const aprilBar = screen.getByRole('button', { name: /Tire A #12 · Apr 1, 2026 to May 1, 2026/ })
  aprilBar.focus()
  await user.keyboard('{Enter}')
  expect(aprilBar.getAttribute('aria-pressed')).toBe('true')
  expect(hooks.pages).toHaveBeenCalledWith(
    expect.objectContaining({
      section: 'evidence',
      part: 'tire-a',
      interval: day('2026-04-01'),
      from: '2026-01-15',
      through: '2026-04-15',
    }),
  )
  expect(activityLinks()).toHaveLength(2)
  const intervalCalls = () =>
    hooks.pages.mock.calls
      .map(([request]) => request as WorkshopQuery)
      .filter(request => request.section === 'intervals')
  const whole = screen.getByRole('button', { name: /show entire interval/i })
  whole.focus()
  await user.keyboard(' ')
  expect(hooks.pages).toHaveBeenLastCalledWith(
    expect.objectContaining({ section: 'evidence', interval: day('2026-04-01'), from: undefined, through: undefined }),
  )
  expect(activityLinks()).toHaveLength(5)
  // The chart, the as-of line and every range-bound query stay as they were.
  expect(markers()).toHaveLength(2)
  expect(allBars()).toHaveLength(3)
  expect(onSnapshot).not.toHaveBeenCalled()
  expect(intervalCalls().length).toBeGreaterThan(0)
  for (const request of intervalCalls()) {
    expect(request).toEqual(expect.objectContaining({ from: '2026-01-15', through: '2026-04-15', asOf: '2026-03-01' }))
  }
  expect(screen.getByRole('button', { name: /show selected period/i })).toBeTruthy()

  await user.click(screen.getByRole('button', { name: /show selected period/i }))
  expect(activityLinks()).toHaveLength(2)
})

it('offers the entire section only where it goes beyond the range', async () => {
  respond()
  const user = userEvent.setup()
  show()
  await user.click(allBars()[2])
  expect(activityLinks()).toHaveLength(2)
  expect(screen.queryByRole('button', { name: /show entire interval/i })).toBeNull()
})

it('leaves the detail and the list to the page that shows the chosen section itself', async () => {
  respond()
  const onSelect = vi.fn()
  const user = userEvent.setup()
  show({ selection: { selected: january, onSelect }, renderList: shown => <p>{shown.length} own rows</p> })
  expect(allBars()[0].getAttribute('aria-pressed')).toBe('true')
  expect(activityLinks()).toHaveLength(0)
  await user.click(allBars()[2])
  expect(onSelect).toHaveBeenCalledExactlyOnceWith(middle)
  await user.click(screen.getByRole('button', { name: /^list$/i }))
  expect(screen.getByText('3 own rows')).toBeTruthy()
})

it('offers the snapshot at the section start without changing the as-of date by itself', async () => {
  respond()
  const onSnapshot = vi.fn()
  const user = userEvent.setup()
  show({ onSnapshot })
  await user.click(allBars()[2])
  expect(onSnapshot).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: /view at mounting time/i }))
  expect(onSnapshot).toHaveBeenCalledExactlyOnceWith(day('2026-02-01'))
})

it('keeps a one-hour section visible in chart and list and reports unresolved mounting entries', async () => {
  const brief = interval({
    partId: 'tire-b',
    start: '2026-02-10T08:00:00Z',
    end: '2026-02-10T09:00:00Z',
  })
  respond(
    view({
      intervals: [january, brief],
      counts: { ...counts, legacyConflicts: 2 },
      legacyConflicts: [
        {
          target: { kind: 'part', id: 'tire-b' },
          record: { kind: 'component', id: 'x' },
          code: 'overlap',
          subject: 'mount',
          action: 'mount',
          source: 'legacy',
        },
        {
          target: { kind: 'part', id: 'tire-a' },
          record: { kind: 'component', id: 'y' },
          code: 'missing_removal',
          subject: 'mount',
          action: 'mount',
          source: 'legacy',
        },
        {
          target: { kind: 'part', id: 'tire-a' },
          record: { kind: 'component', id: 'z' },
          code: 'other_problem',
          subject: 'other',
          action: 'open',
          source: 'legacy',
        },
      ],
    }),
  )
  const user = userEvent.setup()
  show()
  expect(screen.getByText(/2 mounting records need review/i)).toBeTruthy()
  const entries = within(screen.getByText(/2 mounting records need review/i).parentElement as HTMLElement).getAllByRole(
    'listitem',
  )
  expect(entries).toHaveLength(2)
  const bar = screen.getByRole('button', { name: /Tire B #27 · Feb 10, 2026, 8:00\sAM to Feb 10, 2026, 9:00\sAM/ })
  expect(parseFloat(bar.style.width)).toBeGreaterThanOrEqual(0.25)
  await user.click(screen.getByRole('button', { name: /^list$/i }))
  expect(
    screen.getByRole('button', { name: /Tire B #27 · Feb 10, 2026, 8:00\sAM to Feb 10, 2026, 9:00\sAM/ }),
  ).toBeTruthy()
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

it('lists a mounting without any period as its own hatched entry and draws no bar for it', () => {
  respond(
    view({
      intervals: [january],
      counts: { ...counts, legacyConflicts: 1 },
      legacyConflicts: [
        {
          target: { kind: 'part', id: 'tire-b' },
          record: { kind: 'component', id: 'x' },
          code: 'unconfirmed_mount',
          subject: 'mount',
          action: 'mount',
          source: 'legacy',
        },
      ],
    }),
  )
  show({ onSelect: vi.fn() })
  // Only the confirmed section of tire A is a bar.
  expect(allBars()).toHaveLength(1)
  const entry = screen.getByText('Mounting unclear').closest('li') as HTMLElement
  expect(entry.textContent).toContain('Tire B #27')
  expect(entry.textContent).toContain('Mounting is not confirmed')
  expect(entry.textContent).toContain('No period is known')
  const hatched = entry.querySelector<HTMLElement>('[aria-hidden="true"]')
  expect(hatched?.style.backgroundImage).toContain('repeating-linear-gradient')
  expect(within(entry).getByRole('button', { name: 'Tire B #27' })).toBeTruthy()
})

it('ignores conflicts unrelated to mounting and conflicts of other targets', () => {
  respond(
    view({
      counts: { ...counts, legacyConflicts: 2 },
      legacyConflicts: [
        {
          target: { kind: 'part', id: 'tire-b' },
          record: { kind: 'component', id: 'x' },
          code: 'cost_review',
          subject: 'cost',
          action: 'booking',
          source: 'legacy',
        },
        {
          target: { kind: 'gear', id: 'bike' },
          record: { kind: 'gear', id: 'bike' },
          code: 'mount_conflict',
          subject: 'mount',
          action: 'open',
          source: 'legacy',
        },
      ],
    }),
  )
  show()
  expect(screen.queryByText(/mounting records? needs? review/i)).toBeNull()
})

it('marks the as-of section and the selection without relying on colour', async () => {
  respond()
  const user = userEvent.setup()
  show()
  const [, , current] = allBars()
  const [first] = allBars()
  // The as-of section carries text, a current-date state and a heavier outline.
  expect(current.getAttribute('aria-label')).toMatch(/Mounted at snapshot$/)
  expect(current.getAttribute('aria-current')).toBe('date')
  expect(current.className).toContain('border-2')
  expect(first.getAttribute('aria-current')).toBeNull()
  expect(first.getAttribute('aria-label')).not.toMatch(/snapshot/i)
  expect(first.className).not.toContain('border-2')
  // The selected section gains a check mark and a ring, announced as pressed.
  expect(first.querySelector('.lucide-check')).toBeNull()
  await user.click(first)
  expect(first.getAttribute('aria-pressed')).toBe('true')
  expect(first.querySelector('.lucide-check')).not.toBeNull()
  expect(first.className).toContain('ring-2')
  expect(current.querySelector('.lucide-check')).toBeNull()
  expect(current.getAttribute('aria-pressed')).toBe('false')
})

it('exposes the same current-date state on the as-of entry in the list', async () => {
  respond()
  const user = userEvent.setup()
  show()
  await user.click(screen.getByRole('button', { name: /^list$/i }))
  const buttons = within(screen.getByRole('list')).getAllByRole('button')
  expect(buttons.map(button => button.getAttribute('aria-current'))).toEqual([null, null, 'date'])
})

it('narrows chart and list to one assembly group and shows the distance of each part at the right edge', async () => {
  respond()
  const user = userEvent.setup()
  show({
    groupOf: row =>
      row.partId === 'tire-a' ? { key: 'front', label: 'Front wheel' } : { key: 'rear', label: 'Rear wheel' },
  })
  const select = screen.getByRole('combobox', { name: 'Assembly group' })
  expect(
    within(select)
      .getAllByRole('option')
      .map(option => option.textContent),
  ).toEqual(['All assembly groups', 'Front wheel', 'Rear wheel'])
  expect(allBars()).toHaveLength(3)
  await user.selectOptions(select, 'rear')
  expect(allBars()).toHaveLength(1)
  expect(allBars()[0]).toHaveAccessibleName(/Tire B #27/)
  await user.click(screen.getByRole('button', { name: /^list$/i }))
  expect(within(screen.getByRole('list')).getAllByRole('listitem')).toHaveLength(1)
  await user.selectOptions(select, '')
  expect(within(screen.getByRole('list')).getAllByRole('listitem')).toHaveLength(3)
})

it('offers no group filter for a single group and marks a part that is still mounted in the accent colour', () => {
  const open = interval({
    partId: 'tire-a',
    start: day('2026-04-01'),
    end: undefined,
    visible: { start: day('2026-04-01') },
  })
  respond(view({ intervals: [january, open] }))
  show({ groupOf: () => ({ key: 'wheel', label: 'Wheel' }) })
  expect(screen.queryByRole('combobox', { name: 'Assembly group' })).toBeNull()
  const [ended, current] = allBars()
  expect(ended.className).toContain('bg-neutral-300')
  expect(current.className).toContain('bg-accent-DEFAULT ')
})

it('names the last day of a selected range on the axis, not the exclusive end', () => {
  respond()
  show()
  const ticks = Array.from(document.querySelectorAll('time')).map(node => node.lastElementChild?.textContent)
  expect(ticks[0]).toBe('Jan 15, 2026')
  expect(ticks.at(-1)).toBe('Apr 15, 2026')
})

it('fits the chart to the box it sits in and leaves out the date ticks a narrow box has no room for', () => {
  respond()
  show()
  const ticks = Array.from(document.querySelectorAll('time'))
  const chart = ticks[0].closest('.\\@container')
  // No minimum width: a side panel gets no sideways scrolling that cuts off the last ticks.
  expect(chart).not.toBeNull()
  expect(chart?.querySelector('[class*="min-w-[30rem]"]')).toBeNull()
  // Start and end always show; the middle from a medium box, the quarters only on a wide one.
  expect(ticks.map(node => node.className)).toEqual([
    '',
    'hidden @3xl:inline',
    'hidden @lg:inline',
    'hidden @3xl:inline',
    '',
  ])
  // The narrowest box names the days in their short form.
  expect(ticks[0].firstElementChild).toHaveClass('@sm:hidden')
  expect(ticks[0].firstElementChild?.textContent).toBe('1/15/26')
  expect(ticks[0].lastElementChild).toHaveClass('hidden', '@sm:inline')
})

it('counts hours on the axis of a one-day range and scales a one-hour mounting to it', () => {
  const brief = interval({ partId: 'tire-b', start: '2026-02-10T06:00:00Z', end: '2026-02-10T12:00:00Z' })
  respond(view({ range: { start: day('2026-02-10'), end: day('2026-02-11') }, intervals: [brief] }))
  show()
  const ticks = Array.from(document.querySelectorAll('time')).map(node => node.lastElementChild?.textContent)
  expect(ticks[1]).toMatch(/^2\/10, 0?6:00\sAM$/)
  expect(ticks.at(-1)).toMatch(/^2\/11, /)
  expect(allBars()[0].style.width).toBe('25%')
})

it('names moving time and distance of the shown sections of each part, apart from the bars', () => {
  respond()
  show()
  // Tire A has two sections of 30 km and 1:30 h each in the range, tire B one.
  const numbers = [...document.querySelectorAll('ol > li')].map(node => node.textContent)
  expect(numbers[0]).toMatch(/^Tire A #12Distance 60\.0 km · Moving time 3/)
  expect(numbers[1]).toMatch(/^Tire B #27Distance 30\.0 km · Moving time 1/)
  expect(screen.getByText(/bars show how long a part was mounted/i)).toBeTruthy()
})

it('keeps the consecutive parts of a position in one lane and numbers them', () => {
  respond(view({ intervals: [january, { ...middle, position: 'front' }, april] }))
  show()
  expect(screen.getAllByText('Front')).toHaveLength(1)
  const parts = screen.getAllByRole('listitem')
  expect(parts.map(node => node.textContent)).toEqual([
    expect.stringMatching(/^1Tire A #12/),
    expect.stringMatching(/^2Tire B #27/),
  ])
  expect(allBars().map(bar => bar.textContent)).toEqual(['1', '2', '1'])
})

it('separates parts mounted at one position at the same time and parts without a position', () => {
  const twin = interval({ partId: 'tire-b', start: day('2026-01-20'), end: day('2026-03-01') })
  const loose = (partId: string) => interval({ partId, position: undefined, start: day('2026-03-01') })
  expect(timelineLanes([january, twin]).map(lane => lane.parts)).toEqual([['tire-a'], ['tire-b']])
  expect(timelineLanes([loose('tire-a'), loose('tire-b')])).toHaveLength(2)
})

it('leaves an unknown start and a missing end open instead of drawing a limit', () => {
  const taken = interval({ partId: 'tire-a', start: day('2026-02-01'), end: day('2026-03-01') })
  const current = interval({ partId: 'tire-b', start: day('2026-03-01'), end: undefined })
  respond(view({ takenOverAt: day('2026-02-01'), intervals: [taken, current] }))
  show()
  const [first, last] = allBars()
  expect(first).toHaveAccessibleName(/Feb 1, 2026 or earlier to Mar 1, 2026/)
  expect([...first.querySelectorAll('[data-open]')].map(node => node.getAttribute('data-open'))).toEqual(['start'])
  expect([...last.querySelectorAll('[data-open]')].map(node => node.getAttribute('data-open'))).toEqual(['end'])
})

it('starts with the list on a phone and still offers the chart', async () => {
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }))
  respond()
  show()
  expect(screen.getByRole('button', { name: /^list$/i })).toHaveAttribute('aria-pressed', 'true')
  await userEvent.setup().click(screen.getByRole('button', { name: /^timeline$/i }))
  expect(document.querySelector('time')).not.toBeNull()
  vi.unstubAllGlobals()
})

it('groups the account-wide chart by equipment, sorted by position, and folds an equipment away', async () => {
  const gravel = interval({ partId: 'tire-b', gearId: 'gravel', position: 'front', start: day('2026-02-01') })
  const rear = { ...january, position: 'rear' }
  respond(view({ intervals: [gravel, rear, middle, { ...april, position: 'front' }] }))
  const user = userEvent.setup()
  show({
    query: { from: '2026-01-15', through: '2026-04-15' },
    equipmentNames: new Map([
      ['bike', 'Trail bike'],
      ['gravel', 'Gravel bike'],
    ]),
  })
  const groups = screen.getAllByRole('group')
  expect(groups.map(group => group.getAttribute('aria-label'))).toEqual(['Gravel bike', 'Trail bike'])
  const trail = within(groups[1])
  // Front comes before rear; within rear tire A started earlier than tire B.
  expect(
    trail.getAllByRole('button', { name: /^Tire [AB] #\d+ · / }).map(bar => bar.getAttribute('aria-label')),
  ).toEqual([
    expect.stringMatching(/^Tire A #12 · Apr 1/),
    expect.stringMatching(/^Tire A #12 · Jan 1/),
    expect.stringMatching(/^Tire B #27 · Feb 1/),
  ])
  const toggle = screen.getByRole('button', { name: /^Trail bike/, expanded: true })
  expect(toggle).toHaveAttribute('aria-expanded', 'true')
  expect(toggle).toHaveTextContent('2 parts')
  await user.click(toggle)
  expect(toggle).toHaveAttribute('aria-expanded', 'false')
  expect(allBars()).toHaveLength(1)
})

it.each(['both', 'before', 'missing'])('shows position sections in the history list (%s)', async mode => {
  const mounting = {
    ...middle,
    position: mode === 'missing' ? undefined : middle.position,
    positionFrom: mode === 'missing' ? undefined : asOf,
    visible: mode === 'before' ? { start: middle.start, end: asOf } : middle.visible,
    continuesAfter: mode === 'before',
  }
  respond(view({ intervals: [mounting] }))
  const onSelect = vi.fn()
  show({
    renderList: intervals => (
      <IntervalList intervals={intervals} rows={[tireB]} zone="UTC" onSelect={onSelect} selected={mounting} />
    ),
  })
  await userEvent.click(screen.getByRole('button', { name: /^list$/i }))
  const unknown = screen.getByText('Unknown position').closest('li')!
  if (mode === 'both') {
    expect(screen.getByText('rear').closest('li')).toHaveTextContent('Mar 1, 2026 to Apr 1, 2026')
  } else expect(screen.queryByText('rear')).toBeNull()
  if (mode !== 'missing') expect(unknown).toHaveTextContent('Feb 1, 2026 to Mar 1, 2026')
  await userEvent.click(within(unknown).getByRole('button', { pressed: true }))
  expect(onSelect).toHaveBeenCalledExactlyOnceWith(mounting)
})

it('hides a partial lane total when an earlier position section has no separate readings', () => {
  const later = { ...april, partId: middle.partId, position: middle.position, totals: totals({ distance_m: 10000 }) }
  respond(view({ intervals: [{ ...middle, positionFrom: asOf }, later] }))
  show()
  expect(allBars()).toHaveLength(3)
  expect(screen.queryByText(/Distance 10\.0 km/)).toBeNull()
})

it('shows a position only from its proof and keeps the original mounting for selection', async () => {
  const mounting = { ...middle, positionFrom: asOf }
  respond(view({ intervals: [mounting] }))
  const onSelect = vi.fn()
  show({ selection: { onSelect } })
  expect(allBars()).toHaveLength(2)
  const before = screen.getByRole('button', { name: /Feb 1, 2026 to Mar 1, 2026 · Trail bike · Unknown position/ })
  const after = screen.getByRole('button', { name: /Mar 1, 2026 to Apr 1, 2026 · Trail bike · Rear/ })
  expect(before).not.toHaveAttribute('aria-current')
  expect(after).toHaveAttribute('aria-current', 'date')
  expect(parseFloat(after.style.insetInlineStart)).toBeCloseTo((100 * 45) / rangeDays)
  expect(screen.queryAllByText(/30\.0 km/)).toHaveLength(0)
  await userEvent.click(before)
  expect(onSelect).toHaveBeenCalledExactlyOnceWith(mounting)
})

it.each(['rear', 'front'])('respects a recorded %s slot before takeover', slot => {
  const recorded = { partId: middle.partId, gearId: middle.gearId, start: middle.start, slot, end: asOf }
  respond(view({ takenOverAt: asOf, intervals: [{ ...middle, recorded, positionFrom: asOf }] }))
  show()
  expect(allBars()).toHaveLength(slot === 'rear' ? 1 : 2)
  if (slot === 'front') {
    expect(allBars()[0]).toHaveAccessibleName(/Front/)
    expect(allBars()[1]).toHaveAccessibleName(/Mar 1, 2026 to Apr 1, 2026 · Trail bike · Rear/)
    expect(allBars()[1].querySelector('[data-open="start"]')).toBeNull()
  }
})

it('keeps the previous group before a documented position and the original period for selection', async () => {
  const mounting = { ...middle, previousPosition: 'custom-lever', positionFrom: asOf, position: 'shift_lever_left' }
  respond(view({ intervals: [mounting] }))
  const onSelect = vi.fn()
  show({ selection: { onSelect }, positionLabel: key => key })
  expect(allBars()).toHaveLength(2)
  await userEvent.click(screen.getByRole('button', { name: /Feb 1, 2026 to Mar 1, 2026 · Trail bike · custom-lever/ }))
  expect(onSelect).toHaveBeenCalledExactlyOnceWith(mounting)
  expect(
    screen.getByRole('button', { name: /Mar 1, 2026 to Apr 1, 2026 · Trail bike · shift_lever_left/ }),
  ).toBeVisible()
})

it.each([true, false])('omits empty position sections at a clipped boundary (before proof: %s)', before => {
  const visible = before ? { start: middle.start, end: asOf } : { start: asOf, end: middle.end }
  respond(
    view({ intervals: [{ ...middle, visible, positionFrom: asOf, continuesBefore: !before, continuesAfter: before }] }),
  )
  show()
  expect(allBars()).toHaveLength(1)
  expect(allBars()[0]).toHaveAccessibleName(before ? /Unknown position/ : /Rear/)
  expect(allBars()[0].querySelector('[data-open]')).toBeNull()
  expect(screen.getByText(/30\.0 km/)).toBeTruthy()
})

it('uses the mounting bounds for evidence after selecting the later position in the list', async () => {
  respond(view({ intervals: [{ ...middle, positionFrom: asOf }] }))
  show()
  await userEvent.click(screen.getByRole('button', { name: /^list$/i }))
  expect(screen.getByText(/Unknown position/)).toBeTruthy()
  await userEvent.click(screen.getByRole('button', { name: /Mar 1, 2026 to Apr 1, 2026/ }))
  expect(hooks.pages).toHaveBeenCalledWith(
    expect.objectContaining({
      section: 'evidence',
      interval: middle.start,
      position: middle.position,
    }),
  )
})

it.each([
  ['Europe/Berlin', '2026-03-20T23:00:00Z', '2026-03-29T22:00:00Z', '2026-03-28T23:00:00.000Z', 'Mar 29, 2026'],
  ['Europe/Berlin', '2026-10-16T22:00:00Z', '2026-10-25T23:00:00Z', '2026-10-24T22:00:00.000Z', 'Oct 25, 2026'],
  ['UTC', day('2026-03-21'), day('2026-03-30'), '2026-03-29T00:00:00.000Z', 'Mar 29, 2026'],
])('places the last date tick at the start of the final day in %s ending %s to %s', (zone, start, end, at, label) => {
  respond(view({ zone, range: { start, end }, intervals: [interval({ partId: 'tire-a', start, end })] }))
  show()
  const last = Array.from(document.querySelectorAll('time')).at(-1)
  expect(last?.lastElementChild?.textContent).toBe(label)
  expect(last?.dateTime).toBe(at)
})

it('counts hours over two selected calendar days even when they take 49 hours', () => {
  const start = '2026-10-23T22:00:00Z'
  const end = '2026-10-25T23:00:00Z'
  respond(
    view({ zone: 'Europe/Berlin', range: { start, end }, intervals: [interval({ partId: 'tire-a', start, end })] }),
  )
  show()
  expect(Array.from(document.querySelectorAll('time')).at(-1)?.lastElementChild?.textContent).toMatch(/^10\/26, /)
})
