import '@testing-library/jest-dom/vitest'
import { i18n } from '@/i18n/i18n'
import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity, StreamPoint } from '@/api/types'
import { SourcesProvider } from './SourcesContext'
import ComparisonSummaryTable from './ComparisonSummaryTable'
import { setTimeRange } from './useComparisonStore'

const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'en',
  units: 'imperial',
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

function activity(overrides: Partial<Activity>): Activity {
  return {
    id: 'activity-1',
    user_id: 'user-1',
    title: null,
    sport_type: 'cycling',
    sub_type: null,
    is_electric: false,
    is_virtual: false,
    is_commute: false,
    started_at: '2026-05-31T08:00:00Z',
    created_at: '2026-05-31T08:00:00Z',
    updated_at: '2026-05-31T08:00:00Z',
    elapsed_time_s: 3600,
    distance_m: 1609.344,
    elevation_gain_m: 304.8,
    elevation_loss_m: 0,
    avg_speed_ms: 4.4704,
    avg_heart_rate: 150,
    max_heart_rate: 170,
    avg_power_w: 210,
    normalized_power_w: 220,
    avg_cadence: 84,
    tss: 42,
    is_indoor: false,
    tags: [],
    visibility: 'private',
    enrichment_status: 'done',
    needs_classification: false,
    has_gps: true,
    ...overrides,
  }
}

describe('ComparisonSummaryTable units', () => {
  beforeEach(() => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
  })

  it('formats distance, elevation, and speed with the active unit preference', () => {
    render(
      <SourcesProvider
        sources={[
          {
            id: 'source-a',
            label: 'Source A',
            color: '#3b82f6',
            activity: activity({ id: 'activity-a', moving_time_s: 300, elapsed_time_s: 30000 }),
          },
          {
            id: 'source-b',
            label: 'Source B',
            color: '#ef4444',
            activity: activity({
              id: 'activity-b',
              distance_m: 3218.688,
              elevation_gain_m: 609.6,
              avg_speed_ms: 8.9408,
            }),
          },
        ]}
      >
        <ComparisonSummaryTable />
      </SourcesProvider>,
    )

    expect(screen.getByText('8h 20min')).toBeInTheDocument()
    expect(screen.getByText('1.0 mi')).toBeInTheDocument()
    expect(screen.getByText('2,000 ft')).toBeInTheDocument()
    expect(screen.getByText('10.0 mph')).toBeInTheDocument()
    expect(screen.queryByText('1.6 km')).not.toBeInTheDocument()
    expect(screen.queryByText('305 m')).not.toBeInTheDocument()
    expect(screen.queryByText('16.1 km/h')).not.toBeInTheDocument()
  })
})

describe('ComparisonSummaryTable range', () => {
  afterEach(() => setTimeRange(null))

  it('leaves coasting out of the average cadence of a range', () => {
    setTimeRange([0, 2])
    const streams = [80, 0, 90].map((cadence, i) => ({
      time: new Date(Date.UTC(2026, 4, 31, 8, 0, i)).toISOString(),
      cadence,
    })) as StreamPoint[]
    render(
      <SourcesProvider
        sources={[{ id: 'source-a', label: 'Source A', color: '#3b82f6', activity: activity({ id: 'a' }), streams }]}
      >
        <ComparisonSummaryTable />
      </SourcesProvider>,
    )
    expect(screen.getByText('85 rpm')).toBeInTheDocument()
  })
})

describe('ComparisonSummaryTable width', () => {
  it('scrolls sideways within its frame and keeps the labels in place', () => {
    render(
      <SourcesProvider
        sources={[
          { id: 'source-a', label: 'Source A', color: '#3b82f6', activity: activity({ id: 'a' }) },
          { id: 'source-b', label: 'Source B', color: '#ef4444', activity: activity({ id: 'b' }) },
        ]}
      >
        <ComparisonSummaryTable />
      </SourcesProvider>,
    )

    const scroller = screen.getByRole('region', { name: 'Kennzahlen im Vergleich' })
    expect(scroller).toHaveClass('overflow-x-auto')
    expect(scroller).toHaveAttribute('tabindex', '0')
    expect(scroller).toContainElement(screen.getByRole('table'))
    const labels = [...scroller.querySelectorAll('tr > :first-child')]
    expect(labels).toHaveLength(10)
    for (const cell of labels) expect(cell).toHaveClass('sticky', 'left-0')
    expect(screen.getAllByRole('columnheader')).toHaveLength(3)
    const rowHeaders = screen.getAllByRole('rowheader')
    expect(rowHeaders).toHaveLength(9)
    expect(rowHeaders).toEqual(labels.slice(1))
    for (const cell of rowHeaders) expect(cell).toHaveClass('text-left')
  })
})

describe('ComparisonSummaryTable normalized power', () => {
  it('shows the value of the device, else the computed one', () => {
    render(
      <SourcesProvider
        sources={[
          {
            id: 'source-a',
            label: 'Source A',
            color: '#3b82f6',
            activity: activity({ id: 'activity-a', normalized_power_w: 220, computed_np_w: 199 }),
          },
          {
            id: 'source-b',
            label: 'Source B',
            color: '#ef4444',
            activity: activity({ id: 'activity-b', normalized_power_w: null, computed_np_w: 233 }),
          },
        ]}
      >
        <ComparisonSummaryTable />
      </SourcesProvider>,
    )

    const cells = screen.getByRole('rowheader', { name: 'NP' }).closest('tr')?.querySelectorAll('td')
    expect(Array.from(cells ?? [], cell => cell.textContent)).toEqual(['220 W', '233 W'])
  })

  it('marks a normalized power that is being recalculated', () => {
    const pending = { load_recompute_pending: true }
    render(
      <SourcesProvider
        sources={[
          {
            id: 'source-a',
            label: 'Source A',
            color: '#3b82f6',
            activity: activity({ id: 'activity-a', normalized_power_w: 220, ...pending }),
          },
          {
            id: 'source-b',
            label: 'Source B',
            color: '#ef4444',
            activity: activity({ id: 'activity-b', normalized_power_w: 233 }),
          },
        ]}
      >
        <ComparisonSummaryTable />
      </SourcesProvider>,
    )

    const cells = screen.getByRole('rowheader', { name: 'NP' }).closest('tr')?.querySelectorAll('td')
    expect(Array.from(cells ?? [], cell => cell.textContent)).toEqual([
      `220 W${i18n.t('activityStats.recomputePending')}`,
      '233 W',
    ])
  })
})
