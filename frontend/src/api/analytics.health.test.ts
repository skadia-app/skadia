import { afterEach, describe, expect, it, vi } from 'vitest'
import { fetchSleepAnalysis, fetchWeightAnalysis } from './analytics'

afterEach(() => vi.restoreAllMocks())

describe('health analytics response contracts', () => {
  it("keeps the weight endpoint's 204 response as null", async () => {
    const fetch = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(null, { status: 204 }))

    await expect(fetchWeightAnalysis('from=2025-01-01&to=2025-01-31')).resolves.toBeNull()
    expect(fetch).toHaveBeenCalledWith('/api/v1/analytics/weight?from=2025-01-01&to=2025-01-31', expect.any(Object))
  })

  it('keeps empty sleep analysis as an object, not null or an array', async () => {
    const analysis = { points: [], avg_duration_min: 0, avg_score: 0, trend: 'stable' }
    const fetch = vi.spyOn(globalThis, 'fetch').mockResolvedValue(Response.json(analysis))

    await expect(fetchSleepAnalysis('from=2025-01-01&to=2025-01-31')).resolves.toEqual(analysis)
    expect(fetch).toHaveBeenCalledWith('/api/v1/analytics/sleep?from=2025-01-01&to=2025-01-31', expect.any(Object))
  })

  it('passes through populated weight analysis unchanged', async () => {
    const analysis = {
      points: [{ date: '2025-01-01', weight_kg: 70, body_fat_pct: null }],
      current_kg: 70,
      change_30d: -1,
    }
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(Response.json(analysis))

    await expect(fetchWeightAnalysis('from=2025-01-01&to=2025-01-31')).resolves.toEqual(analysis)
  })
})
