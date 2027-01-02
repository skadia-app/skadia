import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  fetchAvalancheStatus,
  fetchGeoNoticeStatus,
  type AvalancheStatus,
  type GeoNoticeStatus,
} from '@/api/geoNotices'

const REFRESH_MS = 10 * 60_000

/** Asks again regularly and when the user returns to the tab. */
function useNoticeStatus<Status extends GeoNoticeStatus>(
  key: string[],
  fetchStatus: () => Promise<Status>,
  enabled: boolean,
  refreshAfter: (status: Status & { clockOffset: number }) => number = () => REFRESH_MS,
) {
  return useQuery({
    queryKey: ['geo-notices', ...key],
    queryFn: async () => {
      const status = await fetchStatus()
      return { ...status, clockOffset: Date.parse(status.server_time) - Date.now() }
    },
    enabled,
    // Without a network the request has to fail, or nobody learns of it.
    networkMode: 'always',
    staleTime: 60_000,
    refetchInterval: ({ state: { data } }) => (data ? refreshAfter(data) : REFRESH_MS),
    refetchOnWindowFocus: 'always',
  })
}

/** How current the closed trails are. */
export const useGeoNoticeStatus = (enabled: boolean) => useNoticeStatus(['status'], fetchGeoNoticeStatus, enabled)

const REFRESH_AFTER_END_MS = 2 * 60_000
const WAIT_FOR_NEXT_MS = 2 * 60 * 60_000

/** Soon again while a report has just ended: the next one is about to come. */
function untilNextReport({ services, clockOffset }: AvalancheStatus & { clockOffset: number }): number {
  const now = Date.now() + clockOffset
  const waiting = services.some(({ until }) => {
    const since = until === null ? -1 : now - Date.parse(until)
    return since >= 0 && since < WAIT_FOR_NEXT_MS
  })
  return waiting ? REFRESH_AFTER_END_MS : REFRESH_MS
}

/** How current the avalanche reports are. */
export const useAvalancheStatus = (enabled: boolean) =>
  useNoticeStatus(['avalanche', 'status'], fetchAvalancheStatus, enabled, untilNextReport)

/**
 * The time of the server in seconds, in steps: notices start and end while the
 * map is open. Five minutes are enough for those that do so at midnight.
 */
export function useServerTime(clockOffset: number, step = 5 * 60): number {
  const read = () => Math.floor((Date.now() + clockOffset) / 1000 / step) * step
  const [now, setNow] = useState(read)
  useEffect(() => {
    const look = () => setNow(read())
    look()
    const timer = setInterval(look, 15_000)
    return () => clearInterval(timer)
  }, [clockOffset, step])
  return now
}
