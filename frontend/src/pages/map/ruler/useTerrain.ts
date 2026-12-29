import { useCallback, useEffect, useMemo, useState } from 'react'
import { getElevationAtVerticesChunked } from '@/api/elevation-chunked'
import { authSession } from '@/lib/authSession'
import { isFeatureUnavailableError } from '@/lib/deploymentCapabilities'
import { terrainSamples } from './terrain'
import type { Leg, Sample } from './types'

async function sampleTerrain(legs: Leg[], signal: AbortSignal) {
  const samples = terrainSamples(legs)
  const coordinates = samples.map(({ point }) => [point.lng, point.lat])
  const heights = await getElevationAtVerticesChunked({ type: 'LineString', coordinates }, null, signal)
  signal.throwIfAborted()
  if (heights.length !== samples.length) throw new Error('Incomplete elevation response')
  // Only the heights correspond one to one. Distances between samples can
  // cut across bends, so keep the original distances along the ruler.
  for (const [i, { ele_m }] of heights.entries()) {
    if (ele_m !== null && !Number.isFinite(ele_m)) throw new Error('Invalid elevation')
    samples[i].height = ele_m
  }
  return samples
}

type Result = { key: string; samples: Sample[]; error: boolean }

export function useTerrain(legs: Leg[], enabled: boolean) {
  // The map remounts on session change. Never resume this measurement under a new login.
  const [session] = useState(() => authSession.streams.signal)
  const [result, setResult] = useState<Result | null>(null)
  const [attempt, setAttempt] = useState(0)
  const retry = useCallback(() => setAttempt(n => n + 1), [])
  // A new array with the same line must not restart the request. Keep the
  // leg boundaries because each leg has its own sampling interval.
  const key = useMemo(() => {
    if (!enabled || !legs.length || legs.some(leg => leg.pending || leg.error)) return null
    return JSON.stringify([attempt, legs.map(leg => leg.path)])
  }, [legs, enabled, attempt])

  useEffect(() => {
    setResult(null)
    if (key === null || session.aborted) return
    const controller = new AbortController()
    const signal = AbortSignal.any([controller.signal, session])
    void sampleTerrain(legs, signal).then(
      samples => {
        if (!signal.aborted) setResult({ key, samples, error: false })
      },
      error => {
        if (!signal.aborted) setResult({ key, samples: [], error: !isFeatureUnavailableError(error) })
      },
    )
    return () => controller.abort()
  }, [key, session])

  const current = result?.key === key ? result : null
  return { samples: current?.samples ?? [], pending: key !== null && !current, error: current?.error ?? false, retry }
}
