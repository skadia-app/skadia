import { useEffect, useState } from 'react'
import { apiDownload } from '@/api/client'

/**
 * Loads an image of the API with the session and returns a blob URL for <img> rendering.
 * Needed because <img src="..."> cannot send Authorization headers.
 * The path is relative to the API base, like the paths of apiClient.
 */
export function useAuthImage(path: string | undefined | null): string | null {
  const [blobUrl, setBlobUrl] = useState<string | null>(null)

  useEffect(() => {
    if (!path) {
      setBlobUrl(null)
      return
    }

    let revoked = false
    const controller = new AbortController()

    apiDownload(path, { signal: controller.signal })
      .then(({ blob }) => {
        if (!revoked) setBlobUrl(URL.createObjectURL(blob))
      })
      .catch(() => {
        if (!revoked) setBlobUrl(null)
      })

    return () => {
      revoked = true
      controller.abort()
      setBlobUrl(prev => {
        if (prev) URL.revokeObjectURL(prev)
        return null
      })
    }
  }, [path])

  return blobUrl
}
