import '@testing-library/jest-dom/vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Capabilities } from '@/api/routes'
import type { SummitVisit } from '@/api/summits'
import { i18n } from '@/i18n/i18n'
import SummitCollectionPage from './SummitCollectionPage'

const mocks = vi.hoisted(() => ({
  useSummitCollection: vi.fn(),
  summitMap: vi.fn(),
  summitMapFullscreen: vi.fn(),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({
    data: { features: { geo_poi_enrichment: { configured: true, available: true } } } as Capabilities,
  }),
}))
vi.mock('@/hooks/useSummitCollection', () => ({
  useSummitCollection: (options: unknown) => mocks.useSummitCollection(options),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/components/summit/SummitMap', () => ({
  default: (props: { summits: SummitVisit[]; onSelectSummit: (summit: SummitVisit, zoom: number) => void }) => {
    mocks.summitMap(props.summits.map(s => s.name))
    return <button onClick={() => props.onSelectSummit(props.summits[0], 14.2)}>select on map</button>
  },
}))
vi.mock('@/components/summit/SummitMapFullscreen', () => ({
  default: (props: { onClose: () => void }) => {
    mocks.summitMapFullscreen(props)
    return <button onClick={props.onClose}>close full screen</button>
  },
}))

function entry(name: string, category: 'summit' | 'pass', subtype: string, elevation: number): SummitVisit {
  return {
    osm_type: 'N',
    osm_id: elevation,
    category,
    subtype,
    name,
    elevation_m: elevation,
    visit_count: 2,
    first_visit: '2026-05-01T00:00:00Z',
    last_visit: '2026-05-02T00:00:00Z',
    lat: 47,
    lng: 11,
    country_codes: [],
  }
}

const entries = [
  entry('Synthetic Peak', 'summit', 'peak', 2100),
  entry('Synthetic Low Peak', 'summit', 'peak', 1200),
  entry('Synthetic Saddle', 'pass', 'saddle', 2600),
  entry('Synthetic Road Pass', 'pass', 'road', 2400),
]

function renderPage(initialEntry = '/analytics/summits') {
  render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <SummitCollectionPage />
    </MemoryRouter>,
  )
}

function statCard(label: string): HTMLElement {
  return screen.getByText(label).parentElement as HTMLElement
}

describe('SummitCollectionPage passes and saddles', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
    mocks.useSummitCollection.mockReturnValue({
      allSummits: entries,
      displaySummits: entries,
      isLoading: false,
      isFiltered: false,
      availableCountries: [],
      availableYears: [],
    })
  })

  it('counts only summits in the stats and shows passes as a secondary figure', () => {
    renderPage()

    const visited = statCard('Visited summits')
    expect(within(visited).getByText('2')).toBeInTheDocument()
    expect(within(visited).getByText('+ 2 passes & saddles')).toBeInTheDocument()

    // The saddle (2600 m) is higher than every summit but is not a summit.
    const highest = statCard('Highest summit')
    expect(within(highest).getByText('Synthetic Peak')).toBeInTheDocument()
    expect(within(statCard('Total ascents')).getByText('4')).toBeInTheDocument()
  })

  it('lists passes and saddles with their label by default', () => {
    renderPage()

    const saddleRow = screen.getByText('Synthetic Saddle').closest('tr') as HTMLElement
    expect(within(saddleRow).getByText('Saddle')).toBeInTheDocument()
    const passRow = screen.getByText('Synthetic Road Pass').closest('tr') as HTMLElement
    expect(within(passRow).getByText('Pass')).toBeInTheDocument()
    const peakRow = screen
      .getAllByText('Synthetic Peak')
      .map(el => el.closest('tr'))
      .find(Boolean) as HTMLElement
    expect(within(peakRow).queryByText('Pass')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Passes & saddles' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('hides passes and saddles from the list and the map with the toggle', async () => {
    const user = userEvent.setup()
    renderPage()

    await user.click(screen.getByRole('button', { name: 'Passes & saddles' }))

    expect(screen.getByRole('button', { name: 'Passes & saddles' })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.queryByText('Synthetic Saddle')).not.toBeInTheDocument()
    expect(screen.queryByText('Synthetic Road Pass')).not.toBeInTheDocument()
    expect(within(statCard('Visited summits')).queryByText('+ 2 passes & saddles')).not.toBeInTheDocument()
    expect(within(statCard('Visited summits')).getByText('2')).toBeInTheDocument()

    // Map view receives the same filtered list.
    const viewButtons = screen.getAllByRole('button')
    await user.click(viewButtons[viewButtons.length - 1])
    expect(mocks.summitMap).toHaveBeenLastCalledWith(['Synthetic Peak', 'Synthetic Low Peak'])
  })

  it('opens a summit in full screen at the zoom of the map, and from the list without one', async () => {
    const user = userEvent.setup()
    renderPage()
    const viewButtons = screen.getAllByRole('button')
    await user.click(viewButtons[viewButtons.length - 1])
    await user.click(screen.getByRole('button', { name: 'select on map' }))
    expect(mocks.summitMapFullscreen.mock.lastCall![0]).toMatchObject({
      // The highest entry comes first.
      initialSelected: entries[2],
      initialCamera: { zoom: 14.2 },
    })

    await user.click(screen.getByRole('button', { name: 'close full screen' }))
    await user.click(viewButtons[viewButtons.length - 2])
    await user.click(screen.getByText('Synthetic Road Pass'))
    const fromList = mocks.summitMapFullscreen.mock.lastCall![0]
    expect(fromList.initialSelected).toBe(entries[3])
    expect(fromList.initialCamera).toBeUndefined()
  })

  it('reads the hidden passes state from the URL', () => {
    renderPage('/analytics/summits?summit_passes=hidden')

    expect(screen.getByRole('button', { name: 'Passes & saddles' })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.queryByText('Synthetic Saddle')).not.toBeInTheDocument()
  })
})
