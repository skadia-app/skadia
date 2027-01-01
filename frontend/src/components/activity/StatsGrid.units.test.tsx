import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity, StreamPoint } from '@/api/types'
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

  it.each([
    [{ computed_np_w: 233 }, '233 W'],
    [{ normalized_power_w: 220, computed_np_w: 233 }, '220 W'],
  ])('shows the normalized power of the device, else the computed one (%o)', (values, shown) => {
    render(<StatsGrid activity={activity(values)} />)

    expect(screen.getByText(shown)).toBeInTheDocument()
  })

  it('marks the values that are renewed with the training load while a new one is due', () => {
    const values = { computed_tss: 71, normalized_power_w: 220, trimp: 88 }
    const { rerender } = render(<StatsGrid activity={activity({ ...values, load_recompute_pending: true })} />)
    for (const shown of ['71', '220 W', '88']) {
      expect(screen.getByText(shown).parentElement).toHaveTextContent('Being recalculated …')
    }
    expect(screen.getAllByText('Being recalculated …')).toHaveLength(3)

    rerender(<StatsGrid activity={activity(values)} />)
    expect(screen.queryByText('Being recalculated …')).not.toBeInTheDocument()
  })

  it.each([
    [2.4, 1.6],
    [0, null],
    [null, 1.6],
    [null, null],
  ])('groups available training effects including zero (%s, %s)', (aerobic, anaerobic) => {
    render(
      <StatsGrid activity={activity({ aerobic_training_effect: aerobic, anaerobic_training_effect: anaerobic })} />,
    )

    const field = screen.queryByText('Training Effect')
    if (aerobic == null && anaerobic == null) {
      expect(field).not.toBeInTheDocument()
      return
    }
    const card = within(field!.parentElement!.parentElement!)
    for (const [label, value] of [
      ['Aerobic', aerobic],
      ['Anaerobic', anaerobic],
    ] as const) {
      if (value == null) {
        expect(card.queryByText(label)).not.toBeInTheDocument()
      } else {
        const part = card.getByText(label).parentElement!
        expect(part).toHaveTextContent(value.toFixed(1))
        expect(part).toHaveAttribute('title', expect.stringContaining(label))
      }
    }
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

const tile = (label: string) => screen.getByText(label).closest('div.rounded-lg') as HTMLElement

describe('StatsGrid average power while pedalling', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  const streams = [200, 0, 0, 200].map((power_w, i) => ({
    time: new Date(Date.UTC(2026, 4, 1, 7, 0, i)).toISOString(),
    power_w,
  })) as StreamPoint[]

  it('is shown below an average that counts coasting', () => {
    render(<StatsGrid activity={activity({ avg_power_w: 100 })} streams={streams} />)
    expect(screen.getByText('200 W while pedalling')).toBeInTheDocument()
  })

  it.each([
    ['both round to the same value', { avg_power_w: 199.6 }, streams],
    ['the average is the same', { avg_power_w: 200 }, streams],
    ['nobody pedals in the sport', { avg_power_w: 100, sport_type: 'running' }, streams],
    ['the activity has no average', {}, streams],
    ['the recording is not loaded', { avg_power_w: 100 }, undefined],
  ])('is left out if %s', (_, overrides, points) => {
    render(<StatsGrid activity={activity(overrides)} streams={points} />)
    expect(screen.queryByText(/while pedalling/)).not.toBeInTheDocument()
  })
})

describe('StatsGrid value sources', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('keeps elapsed, device and moving times independent and distinguishes zero from an unknown timer', () => {
    const times = { elapsed_time_s: 30000, moving_time_s: 900 }
    const { rerender } = render(<StatsGrid activity={activity({ ...times, timer_time_s: 1201 })} />)

    expect(tile('Duration')).toHaveTextContent('8h 20min')
    expect(tile('Device timer')).toHaveTextContent('20m 1s')
    expect(tile('Moving time')).toHaveTextContent('15min')

    rerender(<StatsGrid activity={activity({ ...times, timer_time_s: 0 })} />)
    expect(tile('Device timer')).toHaveTextContent('0s')
    rerender(<StatsGrid activity={activity({ ...times, timer_time_s: null })} />)
    expect(screen.queryByText('Device timer')).not.toBeInTheDocument()
    rerender(<StatsGrid activity={activity(times)} />)
    expect(screen.queryByText('Device timer')).not.toBeInTheDocument()
  })

  it('shows no marker for imported values or without a value check', () => {
    const { rerender } = render(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={valueCheck({})} />)
    expect(document.querySelector('[data-review]')).toBeNull()
    rerender(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={null} />)
    expect(document.querySelector('[data-review]')).toBeNull()
  })

  it('marks distance, elevation (once, at the ascent) and moving time from another source with the source', () => {
    render(
      <StatsGrid
        activity={activity({ moving_time_s: 3000 })}
        valueCheck={valueCheck({ distance: 'gps', elevation: 'recording', moving_time: 'recording' })}
      />,
    )
    expect(within(tile('Distance')).getByRole('img', { name: 'Computed from the GPS recording' })).toBeInTheDocument()
    expect(within(tile('Moving time')).getByRole('img', { name: 'Computed from the recording' })).toBeInTheDocument()
    expect(within(tile('Ascent')).getByRole('img', { name: 'Computed from the recording' })).toBeInTheDocument()
    expect(within(tile('Descent')).queryByRole('img')).toBeNull()
    expect(screen.queryByText('computed')).not.toBeInTheDocument()
  })

  it('names the elevation model for a DEM value and the matching recording for a group value', () => {
    const { rerender } = render(<StatsGrid activity={activity()} valueCheck={valueCheck({ elevation: 'dem' })} />)
    expect(within(tile('Ascent')).getByRole('img', { name: 'Computed with the elevation model (DEM)' })).toBeVisible()
    rerender(<StatsGrid activity={activity()} valueCheck={valueCheck({ distance: 'group' })} />)
    expect(within(tile('Distance')).getByRole('img', { name: 'Taken from the matching recording' })).toBeVisible()
  })

  it('names an automatic correction with its source', () => {
    const vc = valueCheck({ distance: 'gps' })
    vc.distance = { ...vc.distance, decision: { source: 'gps', origin: 'auto' }, review_state: 'open' }
    render(<StatsGrid activity={activity()} valueCheck={vc} />)
    const marker = within(tile('Distance')).getByRole('img', {
      name: 'Corrected automatically: Computed from the GPS recording',
    })
    expect(marker).toHaveAttribute('data-review', 'correction')
  })

  it('makes the markers buttons that open the dialog at their metric when it can be opened', () => {
    const onOpen = vi.fn()
    const vc = valueCheck({ distance: 'gps', elevation: 'recording', moving_time: 'recording' })
    render(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={vc} onOpenValueReview={onOpen} />)
    expect(screen.queryByRole('img')).toBeNull()
    fireEvent.click(within(tile('Distance')).getByRole('button', { name: 'Computed from the GPS recording' }))
    fireEvent.click(within(tile('Ascent')).getByRole('button', { name: 'Computed from the recording' }))
    fireEvent.click(within(tile('Moving time')).getByRole('button', { name: 'Computed from the recording' }))
    expect(onOpen.mock.calls).toEqual([['distance'], ['elevation'], ['moving_time']])
  })
})

describe('StatsGrid tile labels', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('opens the dialog at the metric from the label of distance, ascent and moving time, also without a marker', () => {
    const onOpen = vi.fn()
    render(
      <StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={valueCheck({})} onOpenValueReview={onOpen} />,
    )
    expect(document.querySelector('[data-review]')).toBeNull()
    fireEvent.click(within(tile('Distance')).getByRole('button', { name: 'Correct values: Distance' }))
    fireEvent.click(within(tile('Ascent')).getByRole('button', { name: 'Correct values: Ascent' }))
    fireEvent.click(within(tile('Moving time')).getByRole('button', { name: 'Correct values: Moving time' }))
    expect(onOpen.mock.calls).toEqual([['distance'], ['elevation'], ['moving_time']])
  })

  it('keeps the other labels plain and has no label button without a value check or a way to open the dialog', () => {
    const onOpen = vi.fn()
    const { rerender } = render(
      <StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={valueCheck({})} onOpenValueReview={onOpen} />,
    )
    expect(within(tile('Duration')).queryByRole('button')).toBeNull()
    rerender(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={null} onOpenValueReview={onOpen} />)
    expect(screen.queryByRole('button')).toBeNull()
    rerender(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={valueCheck({})} />)
    expect(screen.queryByRole('button')).toBeNull()
  })

  it('is reachable by keyboard next to the marker, which keeps its own button', () => {
    const onOpen = vi.fn()
    const vc = valueCheck({ distance: 'gps' })
    render(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={vc} onOpenValueReview={onOpen} />)
    const buttons = within(tile('Distance')).getAllByRole('button')
    expect(buttons.map(b => b.getAttribute('aria-label'))).toEqual([
      'Correct values: Distance',
      'Computed from the GPS recording',
    ])
    expect(buttons.every(b => b.tabIndex === 0)).toBe(true)
  })
})

describe('StatsGrid value check markers', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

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

    const distance = within(tile('Distance')).getByRole('img', {
      name: 'Corrected automatically: Computed from the GPS recording',
    })
    expect(distance).toHaveAttribute('title', 'Corrected automatically: Computed from the GPS recording')
    expect(distance.querySelector('svg')).not.toBeNull()
    const moving = within(tile('Moving time')).getByRole('img', { name: 'Value looks implausible' })
    expect(moving.querySelector('.bg-amber-600')).not.toBeNull()
    // Elevation covers ascent and descent: one marker, at the ascent.
    expect(within(tile('Ascent')).getByRole('img', { name: 'Elevation is being changed …' })).toBeInTheDocument()
    expect(within(tile('Descent')).queryByRole('img')).toBeNull()
    // No marker on unrelated tiles, no tinted tile.
    expect(within(tile('Duration')).queryByRole('img')).toBeNull()
    expect(tile('Distance').className).not.toMatch(/bg-/)
  })

  it('shows the average speed that belongs to the distance without lifts', () => {
    const skiDay = {
      sport_type: 'alpine_skiing',
      distance_m: 30 * 1609.344,
      moving_time_s: 7200,
      avg_speed_ms: (15 * 1609.344) / 3600,
      lift_count: 4,
      lift_distance_m: 10 * 1609.344,
      lift_moving_time_s: 3600,
    }
    const { rerender } = render(<StatsGrid activity={activity(skiDay)} />)
    expect(within(tile('Distance')).getByText('20.0 mi')).toBeInTheDocument()
    expect(within(tile('Avg speed')).getByText('20.0 mph')).toBeInTheDocument()

    rerender(<StatsGrid activity={activity({ ...skiDay, exclude_lift_subtraction: true })} />)
    expect(within(tile('Avg speed')).getByText('15.0 mph')).toBeInTheDocument()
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

  it('carries the source marker to the descent when the ascent tile is hidden', () => {
    render(
      <StatsGrid
        activity={activity({ elevation_gain_m: 300, lift_ascent_m: 300, elevation_loss_m: 120 })}
        valueCheck={valueCheck({ elevation: 'dem' })}
      />,
    )
    expect(screen.queryByText('Ascent')).not.toBeInTheDocument()
    expect(
      within(tile('Descent')).getAllByRole('img', { name: 'Computed with the elevation model (DEM)' }),
    ).toHaveLength(1)
  })

  it('marks a preliminary finding of an unchecked activity with the amber dot', () => {
    const vc = valueCheck({})
    vc.distance = {
      ...vc.distance,
      verdict: null,
      preliminary: { verdict: 'impossible', reason_code: 'dist_lower_bound', suggested: { source: 'gps' } },
    }
    render(<StatsGrid activity={activity()} valueCheck={vc} />)
    const marker = within(tile('Distance')).getByRole('img', { name: 'Not checked yet: value looks implausible' })
    expect(marker.querySelector('.bg-amber-600')).not.toBeNull()
    expect(marker).toHaveAttribute('data-review', 'preliminary')
  })

  it('opens the dialog from the amber dot', () => {
    const onOpen = vi.fn()
    const vc = valueCheck({})
    vc.moving_time = { ...vc.moving_time, verdict: 'notable', review_state: 'open' }
    render(<StatsGrid activity={activity({ moving_time_s: 3000 })} valueCheck={vc} onOpenValueReview={onOpen} />)
    fireEvent.click(within(tile('Moving time')).getByRole('button', { name: 'Value looks implausible' }))
    expect(onOpen).toHaveBeenCalledWith('moving_time')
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
