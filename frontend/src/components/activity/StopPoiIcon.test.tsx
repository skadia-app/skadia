import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useQueries, useQuery } from '@tanstack/react-query'
import type { Activity, ActivityStop } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import StopsSection from '../StopsSection'
import MultisportEnrichments from './MultisportEnrichments'

vi.mock('@tanstack/react-query', async importOriginal => ({
  ...(await importOriginal<typeof import('@tanstack/react-query')>()),
  useQuery: vi.fn(),
  useQueries: vi.fn(),
}))

const pin = ['path:M12 2C8.13 2 5 5.13 5 9c0 5.25 7 13 7 13s7-7.75 7-13c0-3.87-3.13-7-7-7z', 'circle:12,9,2.5']
const mountain = ['path:M3 20l6.5-11L13 15l4-6 4 11H3z']
const commonGroups: [string[], string[]][] = [
  [
    ['restaurant', 'fast_food', 'food_court'],
    ['path:M3 2l4 4-4 4', 'path:M5 6h16', 'path:M21 2l-7 7', 'path:M14 9l-7 7 7 7 7-7'],
  ],
  [
    ['cafe', 'biergarten'],
    [
      'path:M17 8h1a4 4 0 0 1 0 8h-1',
      'path:M3 8h14v9a4 4 0 0 1-4 4H7a4 4 0 0 1-4-4V8z',
      'line:6,2,6,4',
      'line:10,2,10,4',
      'line:14,2,14,4',
    ],
  ],
  [['bar', 'pub'], ['path:M8 22h8M12 11v11M5 2h14l-2 7a5 5 0 0 1-10 0L5 2z']],
  [['ice_cream'], ['path:M12 22l4-8H8l4 8z', 'circle:12,10,4']],
  [['alpine_hut', 'wilderness_hut'], mountain],
  [['guest_house', 'hostel', 'hotel'], ['path:M3 7v11M3 11h18M21 7v11M7 11V7a2 2 0 0 1 2-2h6a2 2 0 0 1 2 2v4']],
  [
    ['kiosk', 'bakery', 'butcher'],
    ['path:M6 2L3 6v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6l-3-4z', 'line:3,6,21,6', 'path:M16 10a4 4 0 0 1-8 0'],
  ],
]
const activityGroups: [string[], string[]][] = [
  [['peak', 'summit', 'saddle', 'mountain_pass'], mountain],
  [
    ['viewpoint', 'observation_tower'],
    ['path:M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z', 'circle:12,12,3'],
  ],
  [
    ['waterfall', 'hot_spring', 'cross', 'church', 'monastery', 'cave_entrance', 'beach', 'swimming_area', 'cemetery'],
    ['polygon:12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26'],
  ],
  [['shelter'], ['path:M3 21h18M5 21V7l7-4 7 4v14']],
  [['drinking_water', 'spring'], ['path:M12 2.69l5.66 5.66a8 8 0 11-11.31 0z']],
  [['camp_site', 'picnic_site', 'bbq', 'firepit'], ['path:M12 2L2 22h20L12 2zM12 18v-4']],
  [
    ['supermarket', 'convenience', 'outdoor', 'sports', 'bicycle'],
    ['path:M6 2L3 6v14a2 2 0 002 2h14a2 2 0 002-2V6l-3-4zM3 6h18M16 10a4 4 0 01-8 0'],
  ],
  [
    ['bus_stop', 'station', 'ferry_terminal'],
    ['path:M8 6v6M16 6v6M2 12h20M6 18h12a2 2 0 002-2V6a2 2 0 00-2-2H6a2 2 0 00-2 2v10a2 2 0 002 2zM6 18v2M18 18v2'],
  ],
]

function stop(id: string, overrides: Partial<ActivityStop> = {}): ActivityStop {
  return {
    id,
    started_at: '2026-01-10T10:00:00Z',
    ended_at: '2026-01-10T10:02:00Z',
    duration_s: 120,
    ...overrides,
  }
}

function setResults(data: ActivityStop[], second: ActivityStop[] = [], status = {}) {
  vi.mocked(useQuery).mockReturnValue({ data, isLoading: false, isError: false, ...status } as never)
  vi.mocked(useQueries).mockImplementation(
    (input: { queries: Array<{ queryKey: readonly unknown[] }> }) =>
      input.queries.map((query, index) => ({
        data: query.queryKey[0] === 'activity-stops' ? (index === 0 ? data : second) : [],
        isLoading: false,
        isError: false,
        ...status,
      })) as never,
  )
}

function renderSection(multisport: boolean) {
  return render(
    multisport ? (
      <MultisportEnrichments childActivities={[{ id: 'one' }, { id: 'two' }] as Activity[]} timezone="UTC" />
    ) : (
      <StopsSection activityId="one" timezone="UTC" />
    ),
  )
}

function iconShape(svg: SVGElement) {
  return Array.from(svg.children, child => {
    const attributes = { path: ['d'], circle: ['cx', 'cy', 'r'], line: ['x1', 'y1', 'x2', 'y2'], polygon: ['points'] }
    const names = attributes[child.tagName as keyof typeof attributes]
    expect(names).toBeDefined()
    if (child.tagName === 'path') {
      expect(child).toHaveAttribute('stroke-linecap', 'round')
      expect(child).toHaveAttribute('stroke-linejoin', 'round')
    }
    return `${child.tagName}:${names.map(name => child.getAttribute(name)).join(',')}`
  })
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  setResults([])
})
afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe.each([false, true])('stop presentation (multisport: %s)', multisport => {
  it('preserves every known POI type, fallback, geometry and SVG attributes', () => {
    const cases: [string | undefined, string[]][] = [
      ...commonGroups.flatMap(([types, shape]) => types.map(type => [type, shape] as [string, string[]])),
      ...activityGroups.flatMap(([types, shape]) =>
        types.map(type => [type, multisport ? pin : shape] as [string, string[]]),
      ),
      [undefined, pin],
      ['', pin],
      ['future_poi_type', pin],
    ]
    setResults(cases.map(([poi_type], index) => stop(`poi-${index}`, { poi_name: `Point ${index}`, poi_type })))
    renderSection(multisport)

    cases.forEach(([, shape], index) => {
      const svg = screen.getByText(`Point ${index}`).parentElement!.querySelector('svg')!
      expect(svg).toHaveAttribute('class', 'w-4 h-4 shrink-0 text-neutral-500 dark:text-neutral-400')
      expect(svg).toHaveAttribute('viewBox', '0 0 24 24')
      expect(svg).toHaveAttribute('fill', 'none')
      expect(svg).toHaveAttribute('stroke', 'currentColor')
      expect(svg).toHaveAttribute('stroke-width', '2')
      expect(svg).not.toHaveAttribute('tabindex')
      expect(svg).not.toHaveAttribute('role')
      expect(iconShape(svg)).toEqual(shape)
    })
    expect(screen.getAllByRole('button')).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: /^Stops/ }))
    expect(screen.queryByText('Point 0')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /^Stops/ }))
    expect(screen.getByText('Point 0')).toBeInTheDocument()
  })

  it('preserves the separate title priorities, empty names and pause indicator', () => {
    setResults([
      stop('named', { poi_name: 'Named place', name: 'Ignored name', poi_type: 'restaurant' }),
      stop('typed', { poi_type: 'cafe', name: 'Recorded stop', confidence: 'speed_fallback' }),
      stop('unknown', { poi_type: 'future_poi_type', name: 'Other stop' }),
      stop('unnamed'),
      stop('empty', { poi_name: '', name: 'Empty POI name' }),
    ])
    const { container } = renderSection(multisport)
    const titles = Array.from(
      container.querySelectorAll('div.flex.items-center.gap-3 > span:nth-of-type(2)'),
      el => el.textContent,
    )
    expect(titles).toEqual([
      'Named place',
      multisport ? 'Recorded stop' : 'Cafe',
      'Other stop',
      'Stop',
      multisport ? '' : 'Empty POI name',
    ])
    expect(screen.queryByText('Ignored name')).not.toBeInTheDocument()
    expect(screen.queryByText('Pause') !== null).toBe(!multisport)
    expect(screen.getAllByText('10:00 AM', { selector: 'span' })).toHaveLength(5)
  })

  it('preserves duration filtering and ordering across child activities', () => {
    setResults(
      [
        stop('later', { name: 'Later', started_at: '2026-01-10T12:00:00Z', duration_s: 180 }),
        stop('short', { name: 'Short', duration_s: 119 }),
        stop('threshold', { name: 'Threshold', started_at: '2026-01-10T09:00:00Z' }),
      ],
      [stop('earliest', { name: 'Earliest', started_at: '2026-01-10T08:00:00Z' })],
    )
    const { container } = renderSection(multisport)
    const titles = Array.from(
      container.querySelectorAll('div.flex.items-center.gap-3 > span:nth-of-type(2)'),
      el => el.textContent,
    )
    expect(titles).toEqual(multisport ? ['Earliest', 'Threshold', 'Later'] : ['Later', 'Short', 'Threshold'])
  })

  it.each([{ isLoading: true }, { isError: true }, {}])('keeps an empty section hidden for %o', status => {
    setResults([], [], status)
    const { container } = renderSection(multisport)
    expect(container).toBeEmptyDOMElement()
  })

  it.each([{ isLoading: true }, { isError: true }])('preserves cached-data handling for %o', status => {
    setResults([stop('cached', { name: 'Cached stop' })], [], status)
    const { container } = renderSection(multisport)
    if (multisport) expect(screen.getByText('Cached stop')).toBeInTheDocument()
    else expect(container).toBeEmptyDOMElement()
  })
})
