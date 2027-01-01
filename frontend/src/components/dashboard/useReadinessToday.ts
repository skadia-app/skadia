import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { fetchReadiness, type ReadinessFactor, type ReadinessLevel, type ReadinessResponse } from '@/api/analytics'
import { dayIn } from '@/lib/accountDay'
import { useAccountToday, useUser } from '@/providers/UserProvider'

const HOUR_MS = 60 * 60 * 1000
/** After this age a request starts a new calculation. */
const READINESS_EXPIRES_MS = 6 * HOUR_MS
const ASK_AGAIN_AFTER_S = [20, 60, 120]

export type ReadinessToday =
  | { state: 'value'; score: number; level: ReadinessLevel; factors: ReadinessFactor[] }
  /** The server works on it, or the last value is not of today. */
  | { state: 'calculating' | 'waiting' }
  /** Too few data or none. */
  | { state: 'none' }
  | { state: 'pending' }
  | { state: 'error'; retry: () => void }

/** Whether the server calculates a new value at the moment. */
function calculating(readiness: ReadinessResponse | undefined, askedAt: number): boolean {
  if (!readiness) return false
  return (
    readiness.refusal_reason === 'service_unavailable' ||
    !!readiness.degraded ||
    (!readiness.refused && askedAt - Date.parse(readiness.computed_at) > READINESS_EXPIRES_MS)
  )
}

/** The readiness of today, asked again three times while it is calculated. */
export function useReadinessToday(): ReadinessToday {
  const today = useAccountToday()
  const { timezone } = useUser()
  const { data, dataUpdatedAt, isError, refetch } = useQuery({
    queryKey: ['analytics', 'readiness'],
    queryFn: fetchReadiness,
    staleTime: 5 * 60_000,
  })
  const busy = calculating(data, dataUpdatedAt)
  const [asking, setAsking] = useState(true)

  useEffect(() => {
    if (!busy) return
    setAsking(true)
    const timers = ASK_AGAIN_AFTER_S.map((seconds, i) =>
      setTimeout(async () => {
        await refetch()
        if (i === ASK_AGAIN_AFTER_S.length - 1) setAsking(false)
      }, seconds * 1000),
    )
    return () => timers.forEach(clearTimeout)
  }, [busy, refetch])

  if (!data) return isError ? { state: 'error', retry: () => void refetch() } : { state: 'pending' }
  const { refused, refusal_reason, degraded, score, level, factors, computed_at } = data
  if (!refused && !degraded && score !== null && level !== null && dayIn(new Date(computed_at), timezone) === today) {
    return { state: 'value', score, level, factors: factors ?? [] }
  }
  if (refused && refusal_reason !== 'service_unavailable') return { state: 'none' }
  return { state: busy && asking ? 'calculating' : 'waiting' }
}
