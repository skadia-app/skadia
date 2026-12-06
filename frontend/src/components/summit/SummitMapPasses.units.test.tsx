import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { SummitVisit } from '@/api/summits'
import { createSummitMarker } from './markerUtils'
import SummitMapFullscreen from './SummitMapFullscreen'

const mocks = vi.hoisted(() => ({ entries: [] as SummitVisit[] }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/hooks/useEscapeKey', () => ({ useEscapeKey: vi.fn() }))
vi.mock('@/hooks/useMapLayers', () => ({ useMapLayers: () => ({ base: [] }) }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: { features: {} } }) }))
vi.mock('@/hooks/useSummitCollection', () => ({
  useSummitCollection: () => ({ displaySummits: mocks.entries, availableCountries: [], availableYears: [] }),
}))
vi.mock('./SummitActivityList', () => ({ default: () => null }))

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
    const summit = createSummitMarker(false, vi.fn()).marker.getElement()
    const saddle = createSummitMarker(false, vi.fn(), 'saddle').marker.getElement()
    expect(summit.dataset.kind).toBe('summit')
    expect(saddle.dataset.kind).toBe('saddle')
    expect(saddle.innerHTML).not.toBe(summit.innerHTML)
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
})
