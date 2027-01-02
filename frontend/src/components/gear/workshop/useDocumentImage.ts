import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { downloadGearDocument, type GearImageSize } from '@/api/gear'
import { authSession, useAuthSessionRevision } from '@/lib/authSession'
import { useCurrentUserId } from '@/providers/UserProvider'

/**
 * A smaller copy of a photo document as an address to show, once it is loaded and `wanted`. A browser that cannot show it
 * reports that through `onError`; the address is gone then.
 */
export function useDocumentImage(documentId: string | undefined, size: GearImageSize, wanted = true) {
  const user = useCurrentUserId()
  const session = useAuthSessionRevision()
  const { data: blob } = useQuery({
    queryKey: ['gear-document-image', user, session, documentId, size],
    queryFn: async () => {
      if (!documentId) return null
      const image = await downloadGearDocument(documentId, size)
      return session === authSession.revision ? image : null
    },
    enabled: !!documentId && wanted && user !== 'anon',
    staleTime: Infinity,
    gcTime: 5 * 60_000,
    retry: false,
  })
  const [url, setUrl] = useState<string>()
  const [failed, setFailed] = useState<Blob>()

  useEffect(() => {
    if (!blob) return
    const next = URL.createObjectURL(blob)
    setUrl(next)
    return () => {
      URL.revokeObjectURL(next)
      setUrl(undefined)
    }
  }, [blob])

  return { src: blob && blob !== failed ? url : undefined, onError: () => setFailed(blob ?? undefined) }
}
