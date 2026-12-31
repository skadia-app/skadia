import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { SegmentPerformance } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import { comparePerformance } from '@/lib/segmentOwnTimes'
import { FASTEST_FIRST } from '@/lib/segmentSort'
import { OwnTimesList } from './OwnTimesList'

const ride = (id: string, time: number, values: Partial<SegmentPerformance> = {}): SegmentPerformance => ({
  id,
  activity_id: `activity-${id}`,
  elapsed_time_s: time,
  started_at: '2026-05-20T12:00:00Z',
  traversal_started_at: `2026-05-20T12:00:00Z`,
  day: '2026-05-20',
  sport_type: 'cycling',
  sub_type: 'road',
  leaderboard_sport_type: 'cycling',
  title: `Fahrt ${id}`,
  is_reverse: false,
  ranked: true,
  comparable: true,
  ...values,
})
const placed = (id: string, time: number, rank: number, best: number, values: Partial<SegmentPerformance> = {}) =>
  ride(id, time, { own_rank: rank, own_best_time_s: best, ...values })

function List({ rides, hasRanking = true }: { rides?: SegmentPerformance[]; hasRanking?: boolean }) {
  const [sort, setSort] = useState(FASTEST_FIRST)
  return (
    <MemoryRouter>
      <OwnTimesList
        times={rides?.map(time => comparePerformance(time, hasRanking))}
        hasOwnTimes
        hasRanking={hasRanking}
        sort={sort}
        onSort={setSort}
        isLoading={false}
      />
    </MemoryRouter>
  )
}

const columns = () => screen.getAllByRole('columnheader').map(header => header.textContent)
const rows = () => screen.getAllByRole('row').slice(1)
const cells = (row: HTMLElement) =>
  within(row)
    .getAllByRole('cell')
    .map(cell => cell.textContent)
const titles = () => screen.getAllByRole('link').map(link => link.textContent)

beforeEach(() => i18n.changeLanguage('de'))
afterEach(() => vi.unstubAllGlobals())

describe('own times as a table', () => {
  it('shows rank and gap from the server and keeps them when sorting', () => {
    render(<List rides={[placed('c', 50, 3, 48), placed('a', 48, 1, 48), placed('b', 50, 2, 48)]} />)
    expect(screen.getByText('3 Zeiten, 3 mit Rang')).toBeInTheDocument()
    expect(rows().map(row => cells(row).slice(0, 3))).toEqual([
      ['1', '0:48', ''],
      ['2', '0:50', '+0:02'],
      ['3', '0:50', '+0:02'],
    ])
    const time = screen.getByRole('columnheader', { name: 'Zeit' })
    const date = screen.getByRole('columnheader', { name: 'Datum' })
    expect(time).toHaveAttribute('aria-sort', 'ascending')
    expect(date).toHaveAttribute('aria-sort', 'none')
    fireEvent.click(within(time).getByRole('button'))
    expect(time).toHaveAttribute('aria-sort', 'descending')
    expect(titles()).toEqual(['Fahrt c', 'Fahrt b', 'Fahrt a'])
    expect(cells(rows()[2]).slice(0, 3)).toEqual(['1', '0:48', ''])
    fireEvent.click(within(date).getByRole('button'))
    expect(date).toHaveAttribute('aria-sort', 'descending')
    expect(time).toHaveAttribute('aria-sort', 'none')
  })

  it('gives times without a rank a dash and one reason', () => {
    render(
      <List
        rides={[
          ride('both', 40, { ranked: false, comparable: false }),
          ride('other', 45, { comparable: false }),
          placed('best', 48, 1, 48),
        ]}
      />,
    )
    expect(screen.getByText('3 Zeiten, 1 mit Rang')).toBeInTheDocument()
    const [both, other] = rows()
    expect(cells(both).slice(0, 3)).toEqual(['–', '0:40', '–'])
    expect(both).toHaveTextContent('Nicht gewertet')
    expect(both).not.toHaveTextContent('Andere Version')
    expect(cells(other).slice(0, 3)).toEqual(['–', '0:45', '–'])
    expect(other).toHaveTextContent('Andere Version')
  })

  it('shows heart rate, power and equipment only where a time has them', () => {
    const { rerender } = render(<List rides={[placed('a', 48, 1, 48), placed('b', 50, 2, 48)]} />)
    expect(columns()).toEqual(['Rang', 'Zeit', 'Abstand', 'Datum', 'Aktivität', 'Unterart'])
    rerender(
      <List
        rides={[
          placed('a', 48, 1, 48, { avg_heart_rate: 151.6, avg_power_w: 249.5, gear_name: 'Testrad' }),
          placed('b', 50, 2, 48),
        ]}
      />,
    )
    expect(columns().slice(6)).toEqual(['Puls', 'Watt', 'Ausrüstung'])
    expect(cells(rows()[0]).slice(6)).toEqual(['152', '250', 'Testrad'])
    expect(cells(rows()[1]).slice(6)).toEqual(['–', '–', '–'])
  })

  it('names the sport without a title, marks e-bikes and opens the activity', () => {
    render(<List rides={[placed('a', 48, 1, 48, { title: '', sub_type: 'generic', is_electric: true })]} />)
    expect(screen.getByRole('link', { name: 'Radfahren' })).toHaveAttribute('href', '/activities/activity-a')
    expect(cells(rows()[0])[5]).toBe('E-Bike')
  })

  it('shows hundred times at once and all of them on demand', () => {
    render(<List rides={Array.from({ length: 250 }, (_, i) => placed(String(i + 1), 100 + i, i + 1, 100))} />)
    expect(screen.getByText('250 Zeiten, 250 mit Rang')).toBeInTheDocument()
    expect(rows()).toHaveLength(100)
    fireEvent.click(screen.getByRole('button', { name: '100 weitere anzeigen' }))
    fireEvent.click(screen.getByRole('button', { name: '50 weitere anzeigen' }))
    expect(rows()).toHaveLength(250)
    expect(cells(rows()[249]).slice(0, 3)).toEqual(['250', '5:49', '+4:09'])
    expect(screen.queryByRole('button', { name: /weitere/ })).toBeNull()
  })

  it.each([
    ['a lift from map data', false, { ranked: false }],
    ['an older server', true, { ranked: undefined }],
  ])('shows times without ranks for %s', (_, hasRanking, values) => {
    render(<List hasRanking={hasRanking} rides={[ride('a', 48, values), ride('b', 50, values)]} />)
    expect(columns()).toEqual(['Zeit', 'Datum', 'Aktivität', 'Unterart'])
    expect(screen.getByText('2 Zeiten')).toBeInTheDocument()
    expect(screen.queryByText('Nicht gewertet')).toBeNull()
  })
})

it('shows two lines for each time and a select for the order on narrow screens', () => {
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }))
  render(
    <List
      rides={[
        placed('a', 48, 1, 48, { avg_heart_rate: 150 }),
        placed('b', 50, 2, 48, { day: '2026-06-01' }),
        ride('c', 49, { comparable: false }),
      ]}
    />,
  )
  expect(screen.queryByRole('table')).toBeNull()
  const texts = () => screen.getAllByRole('listitem').map(item => item.textContent)
  expect(texts()).toEqual([
    '1Fahrt a20.05.2026, Rennrad, Puls 1500:48',
    '–Fahrt c20.05.2026, Andere Version, Rennrad0:49–',
    '2Fahrt b01.06.2026, Rennrad0:50+0:02',
  ])
  const order = screen.getByRole('combobox', { name: 'Sortierung' })
  expect(within(order).getAllByRole('option')).toHaveLength(4)
  fireEvent.change(order, { target: { value: 'date-desc' } })
  expect(titles()[0]).toContain('Fahrt b')
})
