import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { apiDownload } from '@/api/client'
import { useDebounce } from '@/lib/useDebounce'
import { orNothing, pictureQuery } from './askAgain'

/**
 * The terrain picture at an address as a blob URL. Null without a picture: the
 * track then stands on the map or on plain ground. A new address aborts the old
 * request.
 */
export function useReliefPicture(path: string | null): string | null {
  // While a window is resized every step would draw a picture.
  const settled = useDebounce(path, 200)
  const wanted = path === null ? null : settled
  const { data: picture } = useQuery({
    queryKey: ['elevation-relief', wanted],
    queryFn: async ({ signal }) => (await orNothing(apiDownload(wanted!, { signal, cache: 'default' })))?.blob ?? null,
    enabled: wanted !== null,
    ...pictureQuery,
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
