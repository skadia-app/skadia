import { useCallback, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { downloadGearDocumentFile, fetchGearDocuments, listComponentDocuments } from '@/api/gear'
import { useWorkshopScope } from '@/api/workshop'
import { authSession, useAuthSessionRevision } from '@/lib/authSession'
import { triggerBlobDownload } from '@/lib/utils'
import { useCurrentUserId } from '@/providers/UserProvider'

interface Options {
  enabled?: boolean
  /** Reads the list again after this many milliseconds, e.g. while a document is still processed. */
  refetchInterval?: number | false
}

/** Documents of one piece of equipment, cached per account and session. */
export function useGearDocuments(gearId: string, { enabled = true, refetchInterval = false }: Options = {}) {
  const user = useCurrentUserId()
  const session = useAuthSessionRevision()
  return useQuery({
    queryKey: ['gear-documents', gearId, user, session],
    queryFn: () => fetchGearDocuments(gearId),
    enabled: enabled && !!gearId && user !== 'anon',
    refetchInterval,
  })
}

/** Documents of one part, cached per account and session. */
export function useComponentDocuments(componentId: string, { enabled = true }: Options = {}) {
  const user = useCurrentUserId()
  const session = useAuthSessionRevision()
  return useQuery({
    queryKey: ['component-documents', componentId, user, session],
    queryFn: () => listComponentDocuments(componentId),
    enabled: enabled && !!componentId && user !== 'anon',
  })
}

/**
 * Reads again what a stored or deleted document changes. Every document counts as a change of the workshop, so a
 * preview started from the state before it would be refused.
 */
export function useDocumentRefresh() {
  const scope = useWorkshopScope()
  return useCallback(() => scope.invalidate(['gear-documents', 'component-documents', 'gear-costs']), [scope])
}

/** Saves documents to the device, one at a time and only for the session that asked. */
export function useDocumentDownload() {
  const session = useAuthSessionRevision()
  const [pending, setPending] = useState<string>()
  const [failed, setFailed] = useState(false)
  const lock = useRef(false)
  async function download(id: string, name?: string) {
    if (lock.current || authSession.revision !== session) return
    lock.current = true
    setPending(id)
    setFailed(false)
    try {
      const { blob, filename } = await downloadGearDocumentFile(id)
      if (authSession.revision === session) triggerBlobDownload(blob, filename ?? name ?? id)
    } catch {
      if (authSession.revision === session) setFailed(true)
    } finally {
      lock.current = false
      setPending(undefined)
    }
  }
  return { pending, failed, download }
}
