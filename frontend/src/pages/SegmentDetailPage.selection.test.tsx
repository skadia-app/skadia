import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  LeaderboardEntry,
  Segment,
  SegmentLeaderboardQuery,
  SegmentPerformance,
  SegmentPerformancesQuery,
  SegmentVersions,
} from '@/api/segments'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import SegmentDetailPage from './SegmentDetailPage'

const api = vi.hoisted(() => ({
  fetchSegment: vi.fn(),
  fetchSegmentPerformances: vi.fn(),
  fetchSegmentLeaderboard: vi.fn(),
  fetchSegmentVersions: vi.fn(),
  getMe: vi.fn(),
}))
const account = vi.hoisted(() => ({ today: '2026-08-14' }))

vi.mock('@/api/segments', async original => ({ ...(await original<object>()), ...api }))
vi.mock('@/api/auth', () => ({ getMe: api.getMe }))
vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: vi.fn() }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/lib/useActiveJobs', () => ({ useActiveJobs: () => ({ jobs: [] }) }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: undefined }) }))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountToday: () => account.today,
}))
const startMap = vi.hoisted(() => vi.fn())
vi.mock('@/components/SegmentDetail/SegmentMinimap', async () => {
  const { useEffect } = await import('react')
  return {
    SegmentMinimap: () => {
      useEffect(() => startMap(), [])
      return <figure aria-label="Streckenkarte" />
    },
  }
})
vi.mock('@/components/SegmentDetail/SegmentVersionsSection', () => ({ SegmentVersionsSection: () => null }))
vi.mock('@/components/SegmentDetail/FavoriteButton', () => ({ FavoriteButton: () => null }))
vi.mock('@/components/target-overlays/TargetOverlayTabs', () => ({ default: () => null }))
vi.mock('@/components/SegmentDetail/SegmentPerformanceChart', () => ({
  SegmentPerformanceChart: ({ performances }: { performances: { title: string; counts: boolean }[] }) => (
    <output aria-label="Verlauf">
      {performances.map(({ title, counts }) => (counts ? title : `(${title})`)).join(' ')}
    </output>
  ),
}))

// A small server with invented rides.

interface Ride {
  id: string
  time: number
  person?: string
  day?: string
  sport?: string
  reverse?: boolean
  subType?: string
  gear?: string
  course?: string
  hidden?: boolean
  unranked?: boolean
}
let rides: Ride[] = []
let segment: Partial<Segment> = {}
const sportOf = (ride: Ride) => ride.sport ?? 'cycling'
const dayOf = (ride: Ride) => ride.day ?? '2026-05-10'
const isOwn = (ride: Ride) => !ride.person

type Query = SegmentLeaderboardQuery & SegmentPerformancesQuery
const matches = (query: Query) => (ride: Ride) =>
  (!query.from || dayOf(ride) >= query.from) &&
  (!query.to || dayOf(ride) <= query.to) &&
  (!query.sub_type || (ride.subType ?? 'road') === query.sub_type) &&
  (!query.gear_id || (ride.gear ?? 'none') === query.gear_id)
const onCourse = (query: Query) => (ride: Ride) =>
  query.scope === 'sport_overall' || (ride.course ?? 'now') === (query.leaderboard_equivalence_group_id ?? 'now')

function performances(query: Query = {}) {
  const shown = rides.filter(isOwn).filter(matches(query))
  const rows = shown.map((ride): SegmentPerformance => {
    const rivals = shown
      .filter(onCourse(query))
      .filter(r => !r.unranked && sportOf(r) === sportOf(ride) && r.reverse === ride.reverse)
      .sort((a, b) => a.time - b.time)
    const place = rivals.indexOf(ride)
    return {
      id: ride.id,
      activity_id: `activity-${ride.id}`,
      title: ride.id,
      elapsed_time_s: ride.time,
      started_at: `${dayOf(ride)}T10:00:00Z`,
      traversal_started_at: `${dayOf(ride)}T10:05:00Z`,
      day: dayOf(ride),
      sport_type: sportOf(ride),
      leaderboard_sport_type: sportOf(ride),
      sub_type: ride.subType ?? 'road',
      is_reverse: !!ride.reverse,
      gear_id: ride.gear,
      gear_name: ride.gear,
      ranked: !ride.unranked,
      comparable: onCourse(query)(ride),
      ...(place >= 0 && { own_rank: place + 1, own_best_time_s: rivals[0].time }),
    }
  })
  return { performances: rows, count: rows.length, filterable: true }
}

const isPublic = (ride: Ride) => !ride.hidden && !ride.unranked

function leaderboard(query: Query = {}): LeaderboardEntry[] {
  const best = new Map<string, Ride>()
  const listed = rides
    .filter(isPublic)
    .filter(matches(query))
    .filter(onCourse(query))
    .filter(ride => sportOf(ride) === query.sport_type && !!ride.reverse === query.is_reverse)
    .sort((a, b) => a.time - b.time)
  for (const ride of listed) if (!best.has(ride.person ?? 'me')) best.set(ride.person ?? 'me', ride)
  const rows = [...best].map(
    ([person, ride], index) =>
      ({
        id: ride.id,
        user_id: person,
        display_name: person === 'me' ? 'Ich' : person,
        elapsed_time_s: ride.time,
        rank_overall: index + 1,
        participant_count: best.size,
        best_time_s: listed[0].time,
        started_at: `${dayOf(ride)}T10:00:00Z`,
        local_date: dayOf(ride),
      }) as LeaderboardEntry,
  )
  // Equal days follow the places.
  if (query.sort === 'date') rows.sort((a, b) => a.local_date!.localeCompare(b.local_date!))
  if (query.order === 'desc') rows.reverse()
  const { limit = 100 } = query
  return [...rows.slice(0, limit), ...rows.slice(limit).filter(row => row.user_id === 'me')]
}
/** Others with the times 101, 102 and so on. */
const crowd = (count: number) =>
  Array.from({ length: count }, (_, i): Ride => ({ id: `p${i}`, person: `Person ${i + 1}`, time: 101 + i }))

function versions(): SegmentVersions {
  const change = '2026-04-01T00:00:00'
  const version = { surface: undefined, position: 1 }
  const courses = [...new Set(rides.map(ride => ride.course ?? 'now'))]
  return {
    reference_version_id: 'now',
    versions: [
      ...(courses.includes('before')
        ? [
            {
              ...version,
              id: 'before',
              leaderboard_group_id: 'before',
              valid_from_at: null,
              valid_until_at: change,
              is_current: false,
            },
          ]
        : []),
      {
        ...version,
        id: 'now',
        leaderboard_group_id: 'now',
        valid_from_at: change,
        valid_until_at: null,
        is_current: true,
      },
    ],
    sports: [...new Set(rides.filter(ride => !ride.unranked).map(sportOf))].map(sport => ({
      sport_type: sport,
      sub_types: ['road', 'gravel_cycling'],
      groups: courses.map(course => {
        const here = rides.filter(ride => sportOf(ride) === sport && (ride.course ?? 'now') === course)
        const choices = (reverse: boolean) => {
          const listed = here.filter(isPublic).filter(ride => !!ride.reverse === reverse)
          return listed.length
            ? {
                sub_types: [...new Set(listed.map(ride => ride.subType ?? 'road'))],
                electric: false,
                non_electric: true,
              }
            : undefined
        }
        return {
          leaderboard_group_id: course,
          public: { forward: !!choices(false), reverse: !!choices(true) },
          filters: { public: { forward: choices(false), reverse: choices(true) } },
        }
      }),
    })),
  }
}

function Address() {
  return <output aria-label="Adresse">{useLocation().search}</output>
}

function open(address = '') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <MemoryRouter initialEntries={[`/segments/seg-1${address}`]}>
      <QueryClientProvider client={client}>
        <Routes>
          <Route path="/segments/:id" element={<SegmentDetailPage />} />
        </Routes>
        <Address />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return client
}

const loaded = () => screen.findByRole('tabpanel')
const text = (name: string) => screen.getByRole('status', { name }).textContent
const chart = () => text('Verlauf')
const address = () => text('Adresse')
const ownTimes = () => within(screen.getByRole('tabpanel')).queryAllByRole('link')
const ownRows = () => ownTimes().map(link => link.textContent)
/** Place and name of every person. Reads the cells directly, as finding hundreds of rows by role takes seconds. */
const people = () =>
  [...document.querySelectorAll<HTMLTableRowElement>('tbody tr')].map(
    ({ cells: [place, name] }) => `${place.textContent} ${name.textContent}`,
  )
const figures = () =>
  [...document.querySelectorAll('header dl > div')].map(
    figure => `${figure.querySelector('dt')?.textContent}: ${figure.querySelector('dd')?.textContent}`,
  )
const tab = (name: string) => screen.getByRole('tab', { name: new RegExp(name) })
const tabs = () => screen.getAllByRole('tab').map(({ textContent }) => textContent)
const show = (name: string) => fireEvent.mouseDown(tab(name))
const field = (name: string) => screen.queryByRole('combobox', { name })
const choose = (name: string, value: string) =>
  fireEvent.change(screen.getByRole('combobox', { name }), { target: { value } })
const press = (name: string) => fireEvent.click(screen.getByText(name, { selector: 'button' }))

const widthListeners = new Set<() => void>()
function setNarrow(narrow: boolean) {
  vi.stubGlobal('matchMedia', () => ({
    matches: !narrow,
    addEventListener: (_: string, listener: () => void) => widthListeners.add(listener),
    removeEventListener: (_: string, listener: () => void) => widthListeners.delete(listener),
  }))
  act(() => widthListeners.forEach(listener => listener()))
}

beforeEach(() => {
  account.today = '2026-08-14'
  segment = {}
  rides = []
  startMap.mockReset()
  api.getMe.mockReset().mockResolvedValue({ user_id: 'me' })
  api.fetchSegment.mockReset().mockImplementation(async () => ({
    id: 'seg-1',
    name: 'Kiesgrubenrunde',
    sport_group: 'bike',
    segment_type: 'standard',
    segment_type_meta: {},
    visibility: 'public',
    created_by: 'other',
    ...segment,
  }))
  api.fetchSegmentPerformances.mockReset().mockImplementation(async (_id, query) => performances(query))
  api.fetchSegmentLeaderboard.mockReset().mockImplementation(async (_id, query) => leaderboard(query))
  api.fetchSegmentVersions.mockReset().mockImplementation(async () => versions())
})
afterEach(() => vi.unstubAllGlobals())

describe('one selection for chart and both lists', () => {
  it('applies the period to all of them and names sport, direction and tab in the address', async () => {
    rides = [
      { id: 'alt', time: 40, day: '2025-06-01' },
      { id: 'neu', time: 50, day: '2026-06-01' },
      { id: 'x', time: 30, person: 'Mira', day: '2025-06-01' },
      { id: 'y', time: 45, person: 'Jonas', day: '2026-06-02' },
    ]
    open()
    await loaded()
    await waitFor(() => expect(ownRows()).toEqual(['alt', 'neu']))
    expect(address()).toBe('')
    press('Dieses Jahr')
    await waitFor(() => expect(ownRows()).toEqual(['neu']))
    expect(chart()).toBe('neu')
    expect(address()).toBe('?tab=mine&sport=cycling&direction=forward&period=thisYear')
    await waitFor(() => expect(tabs()).toEqual(['Meine Zeiten1', 'Bestenliste2']))
    show('Bestenliste')
    await waitFor(() => expect(people()).toEqual(['1 Jonas', '2 Ich']))
    expect(tabs()).toEqual(['Meine Zeiten1', 'Bestenliste2'])
    expect(chart()).toBe('neu')
  })

  it('means the current day by a word in the address', async () => {
    rides = [
      { id: 'gestern', time: 50, day: '2026-08-13' },
      { id: 'heute', time: 60, day: '2026-08-14' },
    ]
    account.today = '2026-08-13'
    open('?period=today')
    await waitFor(() => expect(ownRows()).toEqual(['gestern']))
  })

  it('lets the gear rest on the leaderboard and applies it again to the own times', async () => {
    rides = [
      { id: 'a', time: 40, gear: 'Kiesrad' },
      { id: 'b', time: 50, gear: 'Bergrad' },
    ]
    open()
    await loaded()
    choose('Ausrüstung', 'Kiesrad')
    await waitFor(() => expect(ownRows()).toEqual(['a']))
    expect(chart()).toBe('a')
    show('Bestenliste')
    await waitFor(() => expect(people()).toEqual(['1 Ich']))
    expect(field('Ausrüstung')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Zurücksetzen' })).toBeNull()
    expect(chart()).toBe('a b')
    // The number of the list that opens there, with the gear.
    expect(tabs()).toEqual(['Meine Zeiten1', 'Bestenliste1'])
    expect(api.fetchSegmentLeaderboard.mock.lastCall?.[1]).not.toHaveProperty('gear_id')
    show('Meine Zeiten')
    await waitFor(() => expect(ownRows()).toEqual(['a']))
    expect(field('Ausrüstung')).toHaveValue('Kiesrad')
    press('Zurücksetzen')
    await waitFor(() => expect(ownRows()).toEqual(['a', 'b']))
    expect(address()).toBe('?tab=mine&sport=cycling&direction=forward')
  })

  it('ranks on the chosen course and keeps the times of the others as another version', async () => {
    rides = [
      { id: 'heute', time: 40 },
      { id: 'damals', time: 60, course: 'before', day: '2026-03-01' },
    ]
    open()
    await loaded()
    expect(chart()).toBe('heute (damals)')
    choose('Strecke', 'before')
    await waitFor(() => expect(chart()).toBe('(heute) damals'))
    expect(screen.getByRole('row', { name: /1.*damals/ })).not.toHaveTextContent('Andere Version')
    expect(screen.getByRole('row', { name: /heute/ })).toHaveTextContent('Andere Version')
    show('Bestenliste')
    await waitFor(() => expect(people()).toEqual(['1 Ich']))
    expect(within(screen.getByRole('tabpanel')).getByText('1:00')).toBeInTheDocument()
    choose('Strecke', 'all')
    expect(screen.getByText(/nur bedingt vergleichbar/)).toBeInTheDocument()
  })

  it('offers a sport of which all own times are unranked', async () => {
    rides = [
      { id: 'rad', time: 40 },
      { id: 'lauf', time: 90, sport: 'running', unranked: true },
    ]
    open('?sport=running')
    await waitFor(() => expect(ownRows()).toEqual(['lauf']))
    expect(chart()).toBe('(lauf)')
  })

  it('keeps the selection when the width changes', async () => {
    rides = [
      { id: 'a', time: 40, subType: 'gravel_cycling' },
      { id: 'b', time: 50 },
    ]
    open('?subtype=gravel_cycling')
    await waitFor(() => expect(ownRows()).toEqual(['a']))
    setNarrow(true)
    show('Bestenliste')
    expect(await screen.findByRole('button', { name: 'Filter (1)' })).toBeInTheDocument()
    expect(address()).toContain('subtype=gravel_cycling')
  })

  it('has neither ranks nor a leaderboard on a lift from map data', async () => {
    segment = { segment_type: 'lift', osm_lift_id: 7 }
    rides = [{ id: 'a', time: 40 }]
    open('?tab=leaderboard')
    expect(await screen.findByRole('heading', { name: 'Meine Zeiten' })).toBeInTheDocument()
    expect(screen.queryByRole('columnheader', { name: 'Rang' })).toBeNull()
    expect(api.fetchSegmentLeaderboard).not.toHaveBeenCalled()
  })
})

describe('the address', () => {
  it('counts foreign, unknown and unreadable values as not chosen', async () => {
    rides = [
      { id: 'a', time: 40, gear: 'Kiesrad' },
      { id: 'b', time: 50 },
    ]
    open('?sport=curling&gear=fremd&course=weg&subtype=x&from=2026-02-30&direction=up&tab=x')
    await waitFor(() => expect(ownRows()).toEqual(['a', 'b']))
    expect(api.fetchSegmentPerformances).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('button', { name: 'Zurücksetzen' })).toBeNull()
  })

  it('opens the sport and the tab of a link for somebody with other times', async () => {
    rides = [
      { id: 'a', time: 40, sport: 'running' },
      { id: 'b', time: 50, person: 'Mira' },
    ]
    open('?tab=leaderboard&sport=cycling&direction=forward&period=thisYear')
    await waitFor(() => expect(people()).toEqual(['1 Mira']))
    expect(field('Sportart')).toHaveValue('cycling')
  })

  it('follows the rides when the segment is reversed', async () => {
    rides = [
      { id: 'hoch', time: 90 },
      { id: 'runter1', time: 30, reverse: true },
      { id: 'runter2', time: 31, reverse: true },
    ]
    const client = open()
    await loaded()
    choose('Richtung', 'forward')
    expect(ownRows()).toEqual(['hoch'])
    rides = rides.map(ride => ({ ...ride, reverse: !ride.reverse }))
    await act(async () => invalidateSegmentResults(client))
    await waitFor(() => expect(address()).toContain('direction=reverse'))
    expect(ownRows()).toEqual(['hoch'])
  })
})

describe('order and length of the leaderboard', () => {
  const rowOf = (name: string) => screen.getByText(name).closest('tr')
  const sorted = (name: string) => screen.getByRole('columnheader', { name }).getAttribute('aria-sort')

  it('sorts everybody by date in both lists and shows each person once after two clicks', async () => {
    rides = crowd(250).map((ride, i) => ({ ...ride, day: `2026-0${1 + (i % 7)}-10` }))
    open('?tab=leaderboard')
    await waitFor(() => expect(people()).toHaveLength(100))
    press('Datum')
    await waitFor(() => expect(people()[0]).toBe('245 Person 245'))
    expect(address()).toContain('sort=date-desc')
    press('100 weitere anzeigen')
    await waitFor(() => expect(people()).toHaveLength(200))
    press('50 weitere anzeigen')
    await waitFor(() => expect(people()).toHaveLength(250))
    expect(new Set(people()).size).toBe(250)
    expect(screen.queryByRole('button', { name: /weitere anzeigen/ })).toBeNull()
    show('Meine Zeiten')
    expect(address()).toContain('sort=date-desc')
  })

  it('reverses the places of equal times and keeps gaps to place 1', async () => {
    rides = [
      { id: 'x', time: 50, person: 'Mira' },
      { id: 'y', time: 50, person: 'Jonas' },
      { id: 'z', time: 55, person: 'Lena' },
    ]
    open('?tab=leaderboard&sort=time-desc')
    await waitFor(() => expect(people()).toEqual(['3 Lena', '2 Jonas', '1 Mira']))
    expect(rowOf('Lena')).toHaveTextContent('+0:05')
    expect(rowOf('Mira')).not.toHaveTextContent('+')
    expect(sorted('Zeit')).toBe('descending')
    press('Zeit')
    await waitFor(() => expect(people()).toEqual(['1 Mira', '2 Jonas', '3 Lena']))
    expect(address()).not.toContain('sort')
  })

  it('takes all rows from the longer list, so that a new best time leaves no old gap', async () => {
    rides = crowd(150)
    open('?tab=leaderboard')
    await waitFor(() => expect(people()).toHaveLength(100))
    rides = [{ id: 'neu', time: 90, person: 'Neu' }, ...rides]
    press('50 weitere anzeigen')
    await waitFor(() => expect(people()).toHaveLength(151))
    expect(people().slice(0, 2)).toEqual(['1 Neu', '2 Person 1'])
    expect(rowOf('Person 1')).toHaveTextContent('+0:11')
  })

  it('sets the own entry apart until the list reaches it, with a gap to a hidden place 1', async () => {
    rides = [...crowd(249), { id: 'ich', time: 279.5, day: '2026-01-01' }]
    open('?tab=leaderboard')
    await waitFor(() => expect(people()).toHaveLength(101))
    expect(people().at(-1)).toBe('180 Ich')
    expect(rowOf('Ich')).toHaveClass('border-double')
    expect(rowOf('Ich')).toHaveAttribute('aria-current', 'true')
    press('100 weitere anzeigen')
    await waitFor(() => expect(people()).toHaveLength(200))
    expect(people()[179]).toBe('180 Ich')
    expect(rowOf('Ich')).not.toHaveClass('border-double')
    press('Zeit')
    await waitFor(() => expect(people()[0]).toBe('250 Person 249'))
    expect(rowOf('Person 249')).toHaveTextContent('+4:08')
  })

  it('works on a lap course, which has no direction', async () => {
    segment = { segment_type: 'lap' }
    rides = crowd(120)
    open('?tab=leaderboard')
    await waitFor(() => expect(people()).toHaveLength(100))
    expect(field('Richtung')).toBeNull()
    press('Zeit')
    await waitFor(() => expect(people()[0]).toBe('120 Person 120'))
    press('20 weitere anzeigen')
    await waitFor(() => expect(people()).toHaveLength(120))
    expect(api.fetchSegmentLeaderboard.mock.lastCall?.[1]).toMatchObject({ is_reverse: false, limit: 200 })
  })

  it('keeps the rows when more of them fail to load, and tries again', async () => {
    rides = crowd(150)
    open('?tab=leaderboard')
    await waitFor(() => expect(people()).toHaveLength(100))
    api.fetchSegmentLeaderboard.mockRejectedValueOnce(new Error('offline'))
    press('50 weitere anzeigen')
    expect(await screen.findByRole('alert')).toHaveTextContent('Die Bestenliste konnte nicht geladen werden.')
    expect(people()).toHaveLength(100)
    expect(screen.getByText('150 Personen')).toBeInTheDocument()
    press('Erneut versuchen')
    await waitFor(() => expect(people()).toHaveLength(150))
  })

  it('keeps order and length when the width changes, with a field instead of column headers', async () => {
    rides = crowd(150)
    open('?tab=leaderboard&sort=time-desc')
    await waitFor(() => expect(people()).toHaveLength(100))
    press('50 weitere anzeigen')
    await waitFor(() => expect(people()).toHaveLength(150))
    setNarrow(true)
    press('Dieses Jahr')
    expect(await screen.findByRole('combobox', { name: 'Sortierung' })).toHaveValue('time-desc')
    expect(screen.queryByRole('table')).toBeNull()
    choose('Sortierung', 'time-asc')
    await waitFor(() => expect(address()).not.toContain('sort'))
  })
})

describe('own figures in the header', () => {
  /** Two ways to ride the course, a run and an earlier course. */
  const mixed: Ride[] = [
    { id: 'a', time: 50, gear: 'Kiesrad', day: '2025-06-01' },
    { id: 'b', time: 60, gear: 'Bergrad', subType: 'gravel_cycling' },
    { id: 'zurück', time: 80, reverse: true },
    { id: 'lauf', time: 90, sport: 'running' },
    { id: 'damals', time: 70, course: 'before', day: '2026-03-01' },
    { id: 'x', time: 40, person: 'Mira' },
    { id: 'y', time: 55, person: 'Jonas', subType: 'gravel_cycling' },
    { id: 'z', time: 85, person: 'Mira', reverse: true },
    { id: 'v', time: 65, person: 'Mira', course: 'before', day: '2026-03-01' },
  ]
  const total = [
    'Dein Platz: 2 von 3 Personen',
    'Deine Bestzeit: 0:50',
    'Rückstand auf Platz 1: +0:10',
    'Deine Zeiten: 2',
  ]

  it('do not change with period, subtype, gear, order or tab', async () => {
    rides = mixed
    open()
    await waitFor(() => expect(figures()).toEqual(total))
    // The leaderboard without filters is the one of the header.
    expect(api.fetchSegmentLeaderboard).toHaveBeenCalledOnce()
    press('Dieses Jahr')
    await waitFor(() => expect(ownRows()).not.toContain('a'))
    expect(figures()).toEqual(total)
    press('Gesamt')
    choose('Unterart', 'gravel_cycling')
    await waitFor(() => expect(ownRows()).toEqual(['b']))
    expect(figures()).toEqual(total)
    choose('Unterart', '')
    choose('Ausrüstung', 'Bergrad')
    await waitFor(() => expect(ownRows()).toEqual(['b']))
    expect(figures()).toEqual(total)
    show('Bestenliste')
    fireEvent.click(await screen.findByRole('button', { name: /^Zeit/ }))
    await waitFor(() => expect(address()).toContain('sort='))
    expect(figures()).toEqual(total)
  })

  it('change with sport, direction and course', async () => {
    rides = mixed
    open()
    await waitFor(() => expect(figures()).toEqual(total))
    choose('Richtung', 'reverse')
    await waitFor(() =>
      expect(figures()).toEqual(['Dein Platz: 1 von 2 Personen', 'Deine Bestzeit: 1:20', 'Deine Zeiten: 1']),
    )
    choose('Richtung', 'forward')
    choose('Strecke', 'before')
    await waitFor(() =>
      expect(figures()).toEqual([
        'Dein Platz: 2 von 2 Personen',
        'Deine Bestzeit: 1:10',
        'Rückstand auf Platz 1: +0:05',
        'Deine Zeiten: 1',
      ]),
    )
    choose('Strecke', 'now')
    choose('Sportart', 'running')
    await waitFor(() => expect(figures()).toEqual(['Deine Bestzeit: 1:30', 'Deine Zeiten: 1']))
  })

  it('name a leaderboard that failed and load it again', async () => {
    rides = mixed
    api.fetchSegmentLeaderboard.mockRejectedValueOnce(new Error('offline'))
    open()
    const header = within(await screen.findByRole('banner'))
    expect(await header.findByRole('alert')).toHaveTextContent('Die Bestenliste konnte nicht geladen werden.')
    expect(header.getByText('0:50')).toBeInTheDocument()
    fireEvent.click(header.getByText('Erneut versuchen'))
    await waitFor(() => expect(figures()).toEqual(total))
  })

  it('are missing for a visitor and without own times', async () => {
    rides = mixed
    api.getMe.mockResolvedValue(null)
    open()
    await waitFor(() => expect(people()).toEqual(['1 Mira', '2 Ich', '3 Jonas']))
    expect(figures()).toEqual([])
    expect(api.fetchSegmentLeaderboard).toHaveBeenCalledOnce()
  })

  it('are missing without own times', async () => {
    rides = mixed.filter(ride => ride.person)
    open()
    await waitFor(() => expect(people()).toEqual(['1 Mira', '2 Jonas']))
    expect(figures()).toEqual([])
  })

  it('name no place on a private segment', async () => {
    rides = mixed.filter(isOwn).map(ride => ({ ...ride, hidden: true }))
    segment = { visibility: 'private', created_by: 'me' }
    open()
    await waitFor(() => expect(figures()).toEqual(['Deine Bestzeit: 0:50', 'Deine Zeiten: 2']))
    expect(api.fetchSegmentLeaderboard).not.toHaveBeenCalled()
  })
})

describe('order of the page', () => {
  /** The parts of the page as they are read. */
  const order = () => {
    const parts: [string, string][] = [
      ['Karte', 'figure'],
      ['Titel', 'h1'],
      ['Zahlen', 'header dl'],
      ['Auswahl', 'section[aria-label="Auswahl"]'],
      ['Verlauf', 'output[aria-label="Verlauf"]'],
      ['Reiter', '[role="tablist"]'],
      ['Liste', '[role="tabpanel"] a[href^="/activities/"]'],
    ]
    return parts
      .flatMap(([name, selector]) => {
        const found = document.querySelectorAll(selector)
        if (name !== 'Liste') expect(found.length).toBeLessThan(2)
        return found.length ? [{ name, element: found[0] }] : []
      })
      .sort((a, b) => (a.element.compareDocumentPosition(b.element) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1))
      .map(({ name }) => name)
  }
  const wideOrder = ['Titel', 'Zahlen', 'Auswahl', 'Karte', 'Verlauf', 'Reiter', 'Liste']
  const narrowOrder = ['Karte', 'Titel', 'Zahlen', 'Reiter', 'Auswahl', 'Verlauf', 'Liste']

  it('follows the width and keeps one and the same map', async () => {
    rides = [
      { id: 'a', time: 50 },
      { id: 'x', time: 40, person: 'Mira' },
    ]
    setNarrow(false)
    open()
    await waitFor(() => expect(order()).toEqual(wideOrder))
    const map = screen.getByRole('figure')
    setNarrow(true)
    await waitFor(() => expect(order()).toEqual(narrowOrder))
    expect(screen.getByRole('figure')).toBe(map)
    show('Bestenliste')
    await waitFor(() => expect(order()).toEqual(narrowOrder.slice(0, 5)))
    setNarrow(false)
    await waitFor(() => expect(order()).toEqual(wideOrder.slice(0, 6)))
    expect(screen.getByRole('figure')).toBe(map)
    expect(startMap).toHaveBeenCalledOnce()
  })

  it('keeps the length of a list when the width changes', async () => {
    rides = crowd(150)
    setNarrow(true)
    open('?tab=leaderboard')
    await waitFor(() => press('50 weitere anzeigen'))
    await waitFor(() => expect(screen.getByText('Person 150')).toBeInTheDocument())
    setNarrow(false)
    await waitFor(() => expect(people()).toHaveLength(150))
  })

  it('gives the map the whole width without own times', async () => {
    rides = [{ id: 'x', time: 40, person: 'Mira' }]
    open()
    await waitFor(() => expect(people()).toEqual(['1 Mira']))
    expect(order()).toEqual(['Titel', 'Auswahl', 'Karte', 'Reiter'])
    expect(screen.getByRole('figure').closest('.grid')).not.toHaveClass('grid-cols-2')
  })
})

describe('answers that come late, fail or ignore the filters', () => {
  it('shows only the last of several choices and cancels the others', async () => {
    rides = [
      { id: 'gestern', time: 40, day: '2026-08-13' },
      { id: 'heute', time: 50, day: '2026-08-14' },
    ]
    open('?tab=leaderboard')
    await waitFor(() => expect(people()).toEqual(['1 Ich']))
    const late: (() => void)[] = []
    api.fetchSegmentLeaderboard.mockImplementation(
      (_id, query) => new Promise(resolve => late.push(() => resolve(leaderboard(query)))),
    )
    press('Gestern')
    press('Heute')
    expect(people()).toEqual(['1 Ich'])
    expect(screen.getByText('Lade Bestenliste...')).toBeInTheDocument()
    const [first, second] = api.fetchSegmentLeaderboard.mock.calls.slice(-2).map(call => call[2] as AbortSignal)
    expect([first.aborted, second.aborted]).toEqual([true, false])
    await act(async () => late.reverse().forEach(answer => answer()))
    await waitFor(() => expect(screen.queryByText('Lade Bestenliste...')).toBeNull())
    expect(screen.getByText('0:50')).toBeInTheDocument()
  })

  it('shows a failed leaderboard and loads it again', async () => {
    rides = [{ id: 'a', time: 40 }]
    api.fetchSegmentLeaderboard.mockRejectedValueOnce(new Error('offline'))
    open('?tab=leaderboard')
    const list = within(await loaded())
    expect(await list.findByRole('alert')).toHaveTextContent('Die Bestenliste konnte nicht geladen werden.')
    expect(screen.queryByText('Noch keine Einträge')).toBeNull()
    fireEvent.click(list.getByText('Erneut versuchen', { selector: 'button' }))
    await waitFor(() => expect(people()).toEqual(['1 Ich']))
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('says what is missing only where it is missing', async () => {
    rides = [
      { id: 'a', time: 40 },
      { id: 'x', time: 30, person: 'Mira' },
    ]
    api.fetchSegmentVersions.mockRejectedValue(new Error('offline'))
    open()
    await waitFor(() => expect(ownRows()).toEqual(['a']))
    expect(screen.queryByText('Deine Zeiten konnten nicht geladen werden.')).toBeNull()
    expect(screen.getAllByText('Die Bestenliste konnte nicht geladen werden.')).toHaveLength(1)
  })

  it('does not report own times for a filter that the narrow leaderboard does not show', async () => {
    setNarrow(true)
    rides = [
      { id: 'a', time: 40 },
      { id: 'x', time: 30, person: 'Mira' },
    ]
    api.fetchSegmentPerformances.mockImplementation(async (_id: string, query: Query = {}) => {
      if (query.from) throw new Error('offline')
      return performances(query)
    })
    open('?tab=leaderboard&period=thisYear')
    await waitFor(() => expect(people()).toHaveLength(0))
    expect(await within(await loaded()).findByText('Mira')).toBeInTheDocument()
    await waitFor(() => expect(api.fetchSegmentPerformances).toHaveBeenCalledTimes(2))
    await act(async () => {})
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('does not call the leaderboard empty when the versions cannot be read again', async () => {
    const client = open('?tab=leaderboard')
    expect(await screen.findByText('Noch keine Einträge')).toBeInTheDocument()
    api.fetchSegmentVersions.mockRejectedValue(new Error('offline'))
    await act(async () => invalidateSegmentResults(client))
    expect((await screen.findAllByRole('alert')).length).toBeGreaterThan(0)
    expect(screen.queryByText('Noch keine Einträge')).toBeNull()
  })

  it.each([
    ['from the start', () => true],
    ['only for a filtered request', (query?: Query) => !!query?.sub_type],
  ])('offers no filters if a server ignores them %s, and keeps the period', async (_, isOld) => {
    rides = [
      { id: 'a', time: 40, subType: 'gravel_cycling' },
      { id: 'b', time: 50 },
    ]
    api.fetchSegmentPerformances.mockImplementation(async (_id: string, query?: Query) =>
      isOld(query)
        ? { ...performances({ from: query?.from, to: query?.to }), filterable: undefined }
        : performances(query),
    )
    open('?subtype=gravel_cycling&period=thisYear')
    await waitFor(() => expect(ownRows()).toEqual(['a', 'b']))
    expect(field('Unterart')).toBeNull()
    expect(screen.getByRole('button', { name: 'Dieses Jahr' })).toHaveAttribute('aria-pressed', 'true')
  })
})

describe('empty lists', () => {
  it('leads from private own times against the course to the direction with people in it', async () => {
    rides = [
      ...Array.from({ length: 5 }, (_, i) => ({ id: `p${i}`, time: 40 + i, reverse: true, hidden: true })),
      { id: 'x', time: 30, person: 'Mira' },
    ]
    open()
    await loaded()
    expect(ownRows()).toHaveLength(5)
    show('Bestenliste')
    expect(await screen.findByText(/Du findest sie unter „Meine Zeiten“/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Meine Zeiten öffnen' })).toBeInTheDocument()
    press('Streckenrichtung')
    await waitFor(() => expect(people()).toEqual(['1 Mira']))
    expect(field('Richtung')).toHaveValue('forward')
  })

  it('leads from a sport without own times to the one with them and to the leaderboard', async () => {
    rides = [
      { id: 'a', time: 40 },
      { id: 'x', time: 90, person: 'Mira', sport: 'running' },
    ]
    open('?tab=mine&sport=running')
    expect(await screen.findByText('In dieser Sportart hast du hier keine eigenen Zeiten.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /zurücksetzen/i })).toBeNull()
    press('Bestenliste öffnen')
    await waitFor(() => expect(people()).toEqual(['1 Mira']))
    show('Meine Zeiten')
    press('Radfahren')
    await waitFor(() => expect(ownRows()).toEqual(['a']))
  })

  it('offers the reset where it brings rows', async () => {
    rides = [{ id: 'a', time: 40 }]
    open('?period=today')
    expect(await screen.findByText('Keine Zeit passt zu Zeitraum und Filtern.')).toBeInTheDocument()
    press('Filter zurücksetzen')
    await waitFor(() => expect(ownRows()).toEqual(['a']))
  })

  it('names the course with times', async () => {
    rides = [{ id: 'x', time: 40, person: 'Mira', course: 'before' }]
    open()
    expect(await screen.findByText('Auf dieser Strecke noch keine Zeiten')).toBeInTheDocument()
    press('bis 31.03.2026')
    await waitFor(() => expect(people()).toEqual(['1 Mira']))
  })

  it('does not call own times on another course private', async () => {
    rides = [
      { id: 'a', time: 50, course: 'before' },
      { id: 'x', time: 40, person: 'Mira', course: 'before' },
    ]
    open('?tab=leaderboard')
    expect(await screen.findByText('Auf dieser Strecke noch keine Zeiten')).toBeInTheDocument()
    expect(screen.queryByText(/Du findest sie unter/)).toBeNull()
    press('bis 31.03.2026')
    await waitFor(() => expect(people()).toEqual(['1 Mira', '2 Ich']))
  })
})
