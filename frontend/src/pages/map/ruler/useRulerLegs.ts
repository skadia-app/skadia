import { hashKey } from '@tanstack/react-query'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { authSession } from '@/lib/authSession'
import { distance } from './geometry'
import { gap, routeLeg } from './paths'
import type { Leg, Measurement } from './types'

const MAX_REQUESTS = 2

function pruneRequests(running: Map<string, AbortController>, wanted: Set<string>, results: Map<string, Leg>) {
  for (const [key, request] of running) {
    if (!wanted.has(key)) request.abort()
    if (request.signal.aborted || results.has(key)) running.delete(key)
  }
}

export function useRulerLegs(
  { points, mode, closed, profile }: Measurement,
  available: boolean,
  loadingProfile = false,
) {
  // The map remounts on session change. Never resume this measurement under a new login.
  const [session] = useState(() => authSession.streams.signal)
  const [results, setResults] = useState(() => new Map<string, Leg>())
  const requests = useRef(new Map<string, AbortController>())
  const routing = mode === 'ways' && available ? profile : null
  const pairs = useMemo(() => {
    const settings = routing && hashKey([routing])
    const count = closed && points.length >= 3 ? points.length : points.length - 1
    return Array.from({ length: count }, (_, i) => {
      const from = points[i]
      const to = points[(i + 1) % points.length]
      // Index changes on insertion or removal. Direction and settings still matter.
      const key = settings ? `${settings}:${from.lat},${from.lng}:${to.lat},${to.lng}` : ''
      return { from, to, key }
    })
  }, [points, closed, routing])

  useEffect(() => {
    const running = requests.current
    return () => {
      for (const request of running.values()) request.abort()
      running.clear()
    }
  }, [])

  useEffect(() => {
    const running = requests.current
    const wanted = new Set(pairs.map(pair => pair.key))
    pruneRequests(running, wanted, results)
    if (Array.from(results.keys()).some(key => !wanted.has(key))) {
      setResults(current => new Map(Array.from(current).filter(([key]) => wanted.has(key))))
    }
    if (!routing || session.aborted) return
    for (const { from, to, key } of pairs) {
      if (running.size >= MAX_REQUESTS) break
      if (results.has(key) || running.has(key)) continue
      const request = new AbortController()
      running.set(key, request)
      const signal = AbortSignal.any([request.signal, session])
      void routeLeg(from, to, routing, signal).then(leg => {
        if (signal.aborted) return
        setResults(current => new Map(current).set(key, leg))
      })
    }
  }, [pairs, routing, results, session])

  const retry = useCallback(() => {
    setResults(current => new Map(Array.from(current).filter(([, leg]) => !leg.error)))
  }, [])

  const legs = useMemo(
    () =>
      pairs.map(({ from, to, key }): Leg => {
        if (mode === 'air') return { path: [from, to], length: distance(from, to), approaches: [] }
        return results.get(key) ?? gap(from, to, routing || loadingProfile ? undefined : 'unavailable')
      }),
    [pairs, results, mode, routing, loadingProfile],
  )
  return { legs, retry }
}
