import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ApiError, apiDownload } from '@/api/client'
import { useDebounce } from '@/lib/useDebounce'

/** The answer while the server draws as many pictures as it can. */
function busySeconds(error: unknown): number | null {
  if (!(error instanceof ApiError) || error.status !== 503 || error.json?.code !== 'relief_busy') return null
  const seconds = Number(error.json.retry_after)
  return Number.isFinite(seconds) && seconds > 0 ? seconds : 5
}

/**
 * The terrain picture at an address as a blob URL. Null without a picture: the
 * track then stands on plain ground. A new address aborts the old request.
 */
export function useReliefPicture(path: string | null): string | null {
  // While a window is resized every step would draw a picture.
  const settled = useDebounce(path, 200)
  const wanted = path === null ? null : settled
  const { data: picture } = useQuery({
    queryKey: ['elevation-relief', wanted],
    queryFn: async ({ signal }) => {
      try {
        return (await apiDownload(wanted!, { signal, cache: 'default' })).blob
      } catch (error) {
        // The elevation model does not cover the area, which asking again does not change.
        if (error instanceof ApiError && error.status === 404) return null
        throw error
      }
    },
    enabled: wanted !== null,
    staleTime: Infinity,
    // An error counts as stale and would bring another request each time.
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: (failures, error) => failures < 1 && busySeconds(error) !== null,
    retryDelay: (_, error) => (busySeconds(error) ?? 0) * 1000,
  })

  const [shown, setShown] = useState<{ picture: Blob; url: string } | null>(null)
  useEffect(() => {
    if (!picture) return
    const url = URL.createObjectURL(picture)
    setShown({ picture, url })
    return () => {
      // The same picture can come back, and its address is then a new one.
      setShown(null)
      URL.revokeObjectURL(url)
    }
  }, [picture])

  // The picture of another address does not fit under the track.
  return wanted === path && shown !== null && shown.picture === picture ? shown.url : null
}
