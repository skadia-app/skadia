import { describe, expect, it } from 'vitest'
import type { ValueMetricState } from '@/api/valueCheck'
import {
  parseValueReviewHash,
  valueReviewHash,
  valueReviewItem,
  valueReviewLabel,
  valueReviewTone,
} from './valueReview'

function metric(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return {
    effective_source: 'file',
    effective_value: 12130,
    file_value: 12130,
    file_origin: 'device_session',
    candidates: [],
    suggested: null,
    verdict: null,
    reason_code: null,
    decision: null,
    fallback: false,
    review_state: null,
    acknowledged_at: null,
    version: 1,
    transition: null,
    split_pending: false,
    ...overrides,
  }
}

const PRELIMINARY = {
  verdict: 'impossible' as const,
  reason_code: 'dist_lower_bound',
  suggested: { source: 'gps' as const },
}

describe('value review hash', () => {
  it('round-trips the dialog and each metric', () => {
    expect(valueReviewHash(null)).toBe('#value-check')
    expect(parseValueReviewHash(valueReviewHash(null))).toEqual({ metric: null })
    for (const m of ['distance', 'elevation', 'moving_time'] as const) {
      expect(parseValueReviewHash(valueReviewHash(m))).toEqual({ metric: m })
    }
  })

  it('keeps the anchor of the former section opening the dialog', () => {
    expect(parseValueReviewHash('#value-check-corrections')).toEqual({ metric: null })
  })

  it.each(['', '#', '#value-check-', '#value-check-speed', '#value-checks', '#other', 'value-check'])(
    'asks for no dialog with %j',
    hash => {
      expect(parseValueReviewHash(hash)).toBeNull()
    },
  )
})

describe('preliminary finding as a review item', () => {
  it('is an item of an activity without a stored assessment, in the warning tone', () => {
    const item = valueReviewItem('distance', metric({ preliminary: PRELIMINARY }))
    expect(item).toMatchObject({ kind: 'preliminary', metric: 'distance', preliminary: PRELIMINARY })
    expect(valueReviewTone('preliminary')).toBe('warning')
  })

  it('is no item without a finding, or when an assessment is stored', () => {
    expect(valueReviewItem('distance', metric())).toBeNull()
    expect(valueReviewItem('distance', metric({ preliminary: null }))).toBeNull()
    expect(valueReviewItem('distance', metric({ preliminary: PRELIMINARY, review_state: 'acknowledged' }))).toBeNull()
  })

  it('gives way to a stored open hint and to a running change', () => {
    expect(
      valueReviewItem('distance', metric({ preliminary: PRELIMINARY, review_state: 'open', verdict: 'notable' }))?.kind,
    ).toBe('hint')
    expect(
      valueReviewItem(
        'distance',
        metric({
          preliminary: PRELIMINARY,
          transition: { target_source: 'gps', clear: false, state: 'pending', failed_code: null, requested_at: 'x' },
        }),
      )?.kind,
    ).toBe('pending')
  })

  it('reads as not checked yet', () => {
    const item = valueReviewItem('distance', metric({ preliminary: PRELIMINARY }))
    const t = ((key: string) => key) as never
    expect(item && valueReviewLabel(t, item)).toBe('valueCheck.marker.preliminary')
  })
})
