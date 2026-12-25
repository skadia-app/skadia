import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { SummitVisit } from '@/api/summits'
import { summitFeatureCollection } from './summitClusterLayers'
import SummitMapFullscreen from './SummitMapFullscreen'

const mocks = vi.hoisted(() => ({ entries: [] as SummitVisit[] }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/hooks/useEscapeKey', () => ({ useEscapeKey: vi.fn() }))
vi.mock('@/hooks/useMapLayers', () => ({ useMapLayersMerged: () => ({ base: [] }) }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: { features: {} } }) }))
vi.mock('@/hooks/useSummitCollection', () => ({
  useSummitCollection: () => ({
    displaySummits: mocks.entries,
    availableCountries: [],
    availableYears: ['2026', '2025'],
  }),
}))
vi.mock('@/hooks/useSummitActivities', () => ({
  // Seven visits, one of them in 2026.
  useSummitActivities: (_: SummitVisit, year?: number) => ({
    data: Array.from({ length: year == null ? 7 : year === 2026 ? 1 : 0 }, () => ({})),
  }),
}))
vi.mock('./SummitActivityList', () => ({
  default: ({ summit, year }: { summit: SummitVisit; year?: number }) => (
    <div>{`visits of ${summit.name} in ${year ?? 'all years'}`}</div>
  ),
}))

function entry(name: string, category: 'summit' | 'pass', subtype: string): SummitVisit {
  return {
    osm_type: 'N',
    osm_id: 1,
    category,
    subtype,
    name,
    elevation_m: 1500,
    visit_count: 1,
    first_visit: '2026-05-01T00:00:00Z',
    last_visit: '2026-05-01T00:00:00Z',
    lat: 47.1,
    lng: 11.3,
    country_codes: [],
  }
}

describe('summit map passes and saddles', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    mocks.entries = [
      entry('Synthetic Peak', 'summit', 'peak'),
      entry('Synthetic Saddle', 'pass', 'saddle'),
      entry('Synthetic Road Pass', 'pass', 'road'),
    ]
  })

  it('draws passes and saddles with the pass marker', () => {
    const kinds = summitFeatureCollection(mocks.entries).features.map(f => f.properties.kind)
    expect(kinds).toEqual(['summit', 'pass', 'pass'])
  })

  it('counts summits and passes separately in the fullscreen map', () => {
    render(<SummitMapFullscreen onClose={vi.fn()} />)
    expect(screen.getByText('1 summit')).toBeInTheDocument()
    expect(screen.getByText('+ 2 passes & saddles')).toBeInTheDocument()
  })

  it('drops the pass count when passes are hidden', () => {
    render(<SummitMapFullscreen showPasses={false} onClose={vi.fn()} />)
    expect(screen.getByText('1 summit')).toBeInTheDocument()
    expect(screen.queryByText(/passes/)).not.toBeInTheDocument()
  })

  it('labels a selected saddle', () => {
    render(<SummitMapFullscreen initialSelected={entry('Synthetic Saddle', 'pass', 'saddle')} onClose={vi.fn()} />)
    expect(screen.getByText('Saddle')).toBeInTheDocument()
  })

  it('shows the visits of the selected year', () => {
    render(<SummitMapFullscreen initialSelected={mocks.entries[1]} onClose={vi.fn()} />)
    expect(screen.getByText('visits of Synthetic Saddle in all years')).toBeInTheDocument()
    expect(screen.getByText('visited 7×')).toBeInTheDocument()

    fireEvent.change(screen.getByRole('combobox'), { target: { value: '2026' } })
    expect(screen.getByText('visits of Synthetic Saddle in 2026')).toBeInTheDocument()
    expect(screen.getByText('visited 1×')).toBeInTheDocument()

    fireEvent.change(screen.getByRole('combobox'), { target: { value: '2025' } })
    expect(screen.getByText('visited 0×')).toBeInTheDocument()
  })
})
