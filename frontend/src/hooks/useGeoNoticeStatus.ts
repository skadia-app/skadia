import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { fetchGeoNoticeStatus } from '@/api/geoNotices'

const REFRESH_MS = 10 * 60_000

/** How current the notices are. Asks again regularly and when the user returns to the tab. */
export function useGeoNoticeStatus(enabled: boolean) {
  return useQuery({
    queryKey: ['geo-notices', 'status'],
    queryFn: async () => {
      const status = await fetchGeoNoticeStatus()
      return { ...status, clockOffset: Date.parse(status.server_time) - Date.now() }
    },
    enabled,
    staleTime: 60_000,
    refetchInterval: REFRESH_MS,
    refetchOnWindowFocus: 'always',
  })
}

const STEP_S = 5 * 60

/**
 * The time of the server in seconds, in steps of five minutes: notices start
 * and end while the map is open, mostly at midnight.
 */
export function useServerTime(clockOffset: number): number {
  const read = () => Math.floor((Date.now() + clockOffset) / 1000 / STEP_S) * STEP_S
  const [now, setNow] = useState(read)
  useEffect(() => {
    const look = () => setNow(read())
    look()
    const timer = setInterval(look, 15_000)
    return () => clearInterval(timer)
  }, [clockOffset])
  return now
}
