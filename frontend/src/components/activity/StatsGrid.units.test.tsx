import '@testing-library/jest-dom/vitest'
import { render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity } from '@/api/types'
import type { ValueCheck, ValueMetricState, ValueSource } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { StatsGrid } from './StatsGrid'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

function activity(overrides: Partial<Activity> = {}): Activity {
  return {
    id: 'activity-1',
    user_id: 'user-1',
    title: 'Morning ride',
    sport_type: 'cycling',
    sub_type: null,
    is_electric: false,
    is_virtual: false,
    is_commute: false,
    is_indoor: false,
    exclude_from_heatmap: false,
    exclude_from_stats: false,
    started_at: '2026-05-01T07:00:00Z',
    elapsed_time_s: 3600,
    distance_m: 1609.344,
    elevation_gain_m: 100,
    elevation_loss_m: 50,
    avg_speed_ms: 10,
    max_speed_ms: 12,
    avg_temperature_c: 20,
    tags: [],
    visibility: 'private',
    enrichment_status: 'complete',
    needs_classification: false,
    has_gps: true,
    created_at: '2026-05-01T08:00:00Z',
    updated_at: '2026-05-01T08:00:00Z',
    ...overrides,
  }
}

describe('StatsGrid unit preferences', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('formats distance, elevation, and temperature with the selected user units', () => {
    render(<StatsGrid activity={activity()} />)

    expect(screen.getByText('Distance')).toBeInTheDocument()
    expect(screen.getByText('Ascent')).toBeInTheDocument()
    expect(screen.getByText('Descent')).toBeInTheDocument()
    expect(screen.getByText('Avg temperature')).toBeInTheDocument()
    expect(screen.getByText('1.0 mi')).toBeInTheDocument()
    expect(screen.getByText('+328 ft')).toBeInTheDocument()
    expect(screen.getByText('−164 ft')).toBeInTheDocument()
    expect(screen.getByText('22.4 mph')).toBeInTheDocument()
    expect(screen.getByText('26.8 mph')).toBeInTheDocument()
    expect(screen.getByText('68 °F')).toBeInTheDocument()
  })

  it('formats foot pace and secondary speed with the selected user units', () => {
    render(<StatsGrid activity={activity({ sport_type: 'running', avg_speed_ms: 1609.344 / 600 })} />)

    expect(screen.getByText('Avg pace')).toBeInTheDocument()
    expect(screen.getByText('10:00 min/mi')).toBeInTheDocument()
    expect(screen.getByText('6.0 mph')).toBeInTheDocument()
  })

  it('formats swimming length metrics with the selected user units', () => {
    render(
      <StatsGrid
        activity={activity({
          sport_type: 'swimming',
          pool_length_m: 25,
          avg_stroke_distance_m: 1.25,
        })}
      />,
    )

    expect(screen.getByText('Pool length')).toBeInTheDocument()
    expect(screen.getByText('Avg distance/stroke')).toBeInTheDocument()
    expect(screen.getByText('82 ft')).toBeInTheDocument()
    expect(screen.getByText('4.1 ft')).toBeInTheDocument()
    expect(screen.queryByText('25 m')).not.toBeInTheDocument()
    expect(screen.queryByText('1.25 m')).not.toBeInTheDocument()
  })
})

function metricState(source: ValueSource, value: number): ValueMetricState {
  return {
    effective_source: source,
    effective_value: value,
    file_value: value,
    file_origin: 'device_session',
    candidates: [],
    suggested: null,
    verdict: 'plausible',
    reason_code: null,
    decision: source === 'file' ? null : { source, origin: 'user' },
    fallback: false,
    review_state: null,
    acknowledged_at: null,
    version: 1,
    transition: null,
    split_pending: false,
  }
}

function valueCheck(sources: {
  distance?: ValueSource
  elevation?: ValueSource
  moving_time?: ValueSource
}): ValueCheck {
  return {
    stale: false,
    derived_fields: [],
    recompute_pending: false,
    algorithm_version: 1,
    distance: metricState(sources.distance ?? 'file', 1609.344),
    elevation: metricState(sources.elevation ?? 'file', 100),
    moving_time: metricState(sources.moving_time ?? 'file', 3000),
  }
}

describe('StatsGrid value sources', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('shows no badge for imported values or without a value check', () => {
    const { rerender } = render(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={valueCheck({})} />)
    expect(screen.queryByText('computed')).not.toBeInTheDocument()
    expect(screen.queryByText('DEM')).not.toBeInTheDocument()
    rerender(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={null} />)
    expect(screen.queryByText('computed')).not.toBeInTheDocument()
  })

  it('marks distance, ascent, descent and moving time from another source as computed', () => {
    render(
      <StatsGrid
        activity={activity({ moving_time_s: 3000 })}
        valueCheck={valueCheck({ distance: 'gps', elevation: 'recording', moving_time: 'recording' })}
      />,
    )
    const badges = screen.getAllByText('computed')
    expect(badges).toHaveLength(4)
    expect(badges.map(b => b.getAttribute('title'))).toEqual([
      'GPS recording',
      'Computed from the recording',
      'Recorded altitude',
      'Recorded altitude',
    ])
  })

  it('takes the DEM badge from the value check', () => {
    const { rerender } = render(<StatsGrid activity={activity()} valueCheck={valueCheck({})} />)
    expect(screen.queryByText('DEM')).not.toBeInTheDocument()
    rerender(<StatsGrid activity={activity()} valueCheck={valueCheck({ elevation: 'dem' })} />)
    expect(screen.getByText('DEM')).toBeInTheDocument()
    expect(screen.queryByText('computed')).not.toBeInTheDocument()
  })
})

describe('StatsGrid value check markers', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  const tile = (label: string) => screen.getByText(label).closest('div.rounded-lg') as HTMLElement

  it('shows no marker while nothing is open or running', () => {
    render(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={valueCheck({})} />)
    expect(document.querySelector('[data-review]')).toBeNull()
  })

  it('marks each affected tile with a quiet dot or spinner and the state as its label', () => {
    const vc = valueCheck({ distance: 'gps' })
    vc.distance = { ...vc.distance, decision: { source: 'gps', origin: 'auto' }, review_state: 'open' }
    vc.moving_time = { ...vc.moving_time, verdict: 'notable', review_state: 'open' }
    vc.elevation = {
      ...vc.elevation,
      transition: { target_source: 'dem', clear: false, state: 'pending', failed_code: null, requested_at: 'x' },
    }
    render(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={vc} />)

    const distance = within(tile('Distance')).getByRole('img', { name: 'Corrected automatically' })
    expect(distance).toHaveAttribute('title', 'Corrected automatically')
    expect(distance.querySelector('.border-accent-DEFAULT')).not.toBeNull()
    const moving = within(tile('Moving time')).getByRole('img', { name: 'Value looks implausible' })
    expect(moving.querySelector('.bg-amber-600')).not.toBeNull()
    // Elevation covers ascent and descent: one marker, at the ascent.
    expect(within(tile('Ascent')).getByRole('img', { name: 'Elevation is being changed …' })).toBeInTheDocument()
    expect(within(tile('Descent')).queryByRole('img')).toBeNull()
    // No marker on unrelated tiles, no tinted tile.
    expect(within(tile('Duration')).queryByRole('img')).toBeNull()
    expect(tile('Distance').className).not.toMatch(/bg-/)
  })

  it('puts the elevation marker at the descent when there is no ascent tile', () => {
    const vc = valueCheck({})
    vc.elevation = { ...vc.elevation, verdict: 'notable', review_state: 'open' }
    // Lift ascent covers the whole gain: no net ascent, the ascent tile is hidden.
    render(
      <StatsGrid
        activity={activity({ elevation_gain_m: 300, lift_ascent_m: 300, elevation_loss_m: 120 })}
        valueCheck={vc}
      />,
    )
    expect(screen.queryByText('Ascent')).not.toBeInTheDocument()
    expect(within(tile('Descent')).getAllByRole('img', { name: 'Value looks implausible' })).toHaveLength(1)
  })

  it('keeps the elevation marker when neither ascent nor descent has a value', () => {
    const vc = valueCheck({})
    vc.elevation = { ...vc.elevation, verdict: 'notable', review_state: 'open' }
    render(<StatsGrid activity={activity({ elevation_gain_m: 0, elevation_loss_m: 0 })} valueCheck={vc} />)
    const ascent = within(tile('Ascent'))
    expect(ascent.getAllByRole('img', { name: 'Value looks implausible' })).toHaveLength(1)
    expect(ascent.getByText('+0 ft')).toBeInTheDocument()
    expect(screen.queryByText('Descent')).not.toBeInTheDocument()
  })

  it('shows no ascent tile without a marker when there is no elevation at all', () => {
    render(<StatsGrid activity={activity({ elevation_gain_m: 0, elevation_loss_m: 0 })} valueCheck={valueCheck({})} />)
    expect(screen.queryByText('Ascent')).not.toBeInTheDocument()
    expect(screen.queryByText('Descent')).not.toBeInTheDocument()
  })

  it('carries the DEM label to the descent when the ascent tile is hidden', () => {
    render(
      <StatsGrid
        activity={activity({ elevation_gain_m: 300, lift_ascent_m: 300, elevation_loss_m: 120 })}
        valueCheck={valueCheck({ elevation: 'dem' })}
      />,
    )
    expect(screen.queryByText('Ascent')).not.toBeInTheDocument()
    expect(within(tile('Descent')).getByText('DEM')).toBeInTheDocument()
  })

  it('marks a failed change in red', () => {
    const vc = valueCheck({})
    vc.distance = {
      ...vc.distance,
      transition: { target_source: 'gps', clear: false, state: 'failed', failed_code: 'no_gps', requested_at: 'x' },
    }
    render(<StatsGrid activity={activity()} valueCheck={vc} />)
    const marker = within(tile('Distance')).getByRole('img', { name: 'Distance could not be changed' })
    expect(marker.querySelector('.bg-red-500')).not.toBeNull()
  })
})
