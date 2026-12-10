import { describe, expect, it } from 'vitest'

import type {
  ValueCheck,
  ValueCheckStatus,
  ValueMetricState,
  ValuePreliminary,
  ValueTransition,
} from '@/api/valueCheck'
import { valueCheckFingerprint } from './valueCheckFingerprint'

function metric(version: number, transition: ValueTransition | null = null): ValueMetricState {
  return {
    effective_source: 'file',
    effective_value: 1000,
    file_value: 1000,
    file_origin: 'device_session',
    candidates: [],
    suggested: null,
    verdict: null,
    reason_code: null,
    decision: null,
    fallback: false,
    review_state: null,
    acknowledged_at: null,
    version,
    transition,
    split_pending: false,
  }
}

const pending: ValueTransition = {
  target_source: 'dem',
  clear: false,
  state: 'pending',
  failed_code: null,
  requested_at: '2026-01-01T10:00:00Z',
  split: { split_at: '2026-01-01T09:00:00Z', new_activity_id: 'new-1', done: false },
}

function full(over: Partial<ValueCheck> = {}): ValueCheck {
  return {
    stale: false,
    derived_fields: [],
    recompute_pending: false,
    algorithm_version: 1,
    distance: metric(2),
    elevation: metric(5, pending),
    moving_time: metric(0),
    ...over,
  }
}

function statusOf(vc: ValueCheck): ValueCheckStatus {
  return {
    recompute_pending: vc.recompute_pending,
    metrics: {
      distance: { version: vc.distance.version, transition: vc.distance.transition },
      elevation: { version: vc.elevation.version, transition: vc.elevation.transition },
      moving_time: { version: vc.moving_time.version, transition: vc.moving_time.transition },
    },
  }
}

describe('valueCheckFingerprint', () => {
  it('is equal for the full object and its status projection', () => {
    const vc = full()
    expect(valueCheckFingerprint(statusOf(vc))).toBe(valueCheckFingerprint(vc))
  })

  it('ignores fields outside the fingerprint', () => {
    const a = full()
    const b = full({ stale: true, derived_fields: ['speed_ms'] })
    expect(valueCheckFingerprint(a)).toBe(valueCheckFingerprint(b))
  })

  it('changes with each tracked part', () => {
    const base = valueCheckFingerprint(full())
    const variants: ValueCheck[] = [
      full({ recompute_pending: true }),
      full({ distance: metric(3) }),
      full({ elevation: metric(5, { ...pending, state: 'failed', failed_code: 'no_gps' }) }),
      full({ elevation: metric(5, { ...pending, requested_at: '2026-01-01T10:05:00Z' }) }),
      full({ elevation: metric(5, { ...pending, target_source: 'file' }) }),
      full({ elevation: metric(5, { ...pending, clear: true }) }),
      full({ elevation: metric(5, { ...pending, split: { ...pending.split!, done: true } }) }),
      full({ elevation: metric(5, null) }),
    ]
    for (const v of variants) expect(valueCheckFingerprint(v)).not.toBe(base)
  })

  it('reads a status without metrics (an activity without a value check)', () => {
    const none = valueCheckFingerprint({ recompute_pending: false, metrics: null })
    expect(none).toBe(JSON.stringify([false, null, null, null]))
    expect(none).not.toBe(valueCheckFingerprint(full()))
  })

  describe('preliminary assessment', () => {
    const prelim: ValuePreliminary = {
      verdict: 'impossible',
      reason_code: 'elevation_gain_impossible',
      reason_params: { gain_m: 727 },
      suggested: { source: 'recording' },
    }
    const withPrelim = (p: ValuePreliminary | null) => full({ elevation: { ...metric(5, pending), preliminary: p } })

    it('changes with each part of the preliminary assessment', () => {
      const base = valueCheckFingerprint(withPrelim(prelim))
      expect(base).not.toBe(valueCheckFingerprint(full()))
      const variants: (ValuePreliminary | null)[] = [
        null,
        { ...prelim, verdict: 'notable' },
        { ...prelim, reason_code: 'other' },
        { ...prelim, reason_params: { gain_m: 800 } },
        { ...prelim, suggested: null },
        { ...prelim, suggested: { source: 'group', source_activity_id: 'sib-1' } },
      ]
      for (const v of variants) expect(valueCheckFingerprint(withPrelim(v))).not.toBe(base)
    })

    it('treats an absent and a null assessment alike', () => {
      expect(valueCheckFingerprint(withPrelim(null))).toBe(valueCheckFingerprint(full()))
    })

    it('does not make a status that cannot report it differ from its full read', () => {
      const vc = withPrelim(prelim)
      expect(valueCheckFingerprint(statusOf(vc))).not.toBe(valueCheckFingerprint(vc))
      expect(valueCheckFingerprint(statusOf(vc), vc)).toBe(valueCheckFingerprint(vc))
    })

    it('follows a status that does report it', () => {
      const vc = withPrelim(prelim)
      const status = statusOf(vc)
      status.metrics!.elevation.preliminary = { ...prelim, verdict: 'notable' }
      expect(valueCheckFingerprint(status, vc)).not.toBe(valueCheckFingerprint(vc))
      status.metrics!.elevation.preliminary = prelim
      expect(valueCheckFingerprint(status, vc)).toBe(valueCheckFingerprint(vc))
    })
  })
})
