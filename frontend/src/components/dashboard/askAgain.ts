import { ApiError } from '@/api/client'

/** The seconds after which a server that is busy wants to be asked again. */
function busySeconds(error: unknown): number | null {
  if (!(error instanceof ApiError) || error.status !== 503) return null
  if (!String(error.json?.code).endsWith('_busy')) return null
  const seconds = Number(error.json?.retry_after)
  return Number.isFinite(seconds) && seconds > 0 ? seconds : 5
}

/** For what is drawn below the track: it does not change, and a busy server is asked once more. */
export const pictureQuery = {
  staleTime: Infinity,
  // An error counts as stale and would bring another request each time.
  refetchOnWindowFocus: false,
  refetchOnReconnect: false,
  retry: (failures: number, error: unknown) => failures < 1 && busySeconds(error) !== null,
  retryDelay: (_: number, error: unknown) => (busySeconds(error) ?? 0) * 1000,
}

/** The answer of a request, or null where there is nothing for the area, which asking again does not change. */
export async function orNothing<T>(request: Promise<T>): Promise<T | null> {
  try {
    return await request
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return null
    throw error
  }
}
