import { describe, expect, it } from 'vitest'
import type { Activity } from '@/api/types'
import { refetchWhileLoadPending } from './trainingValues'

describe('refetchWhileLoadPending', () => {
  it('reads less often the longer the new load takes', () => {
    const start = Date.parse('2026-05-31T08:00:00Z')
    const state = { data: { load_recompute_pending: true } as Activity, dataUpdatedAt: start }
    const query = { state }
    expect(refetchWhileLoadPending(query)).toBe(10_000)
    state.dataUpdatedAt = start + 4 * 60_000
    expect(refetchWhileLoadPending(query)).toBe(60_000)
    state.dataUpdatedAt = start + 3 * 60 * 60_000
    expect(refetchWhileLoadPending(query)).toBe(5 * 60_000)

    // The next wait starts anew.
    state.data = {} as Activity
    expect(refetchWhileLoadPending(query)).toBe(false)
    state.data = { load_recompute_pending: true } as Activity
    expect(refetchWhileLoadPending(query)).toBe(10_000)
  })
})
