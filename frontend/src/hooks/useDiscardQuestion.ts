import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useIsMounted } from './useIsMounted'
import { useWarnBeforeUnload } from './useWarnBeforeUnload'

type SwitchGuardPhase = 'request' | 'discard' | 'afterSave'

export interface DiscardSwitchRequest<T = void> {
  target: T
  apply: (target: T) => void
  onCancel?: () => void
  /** Re-verified right before applying the switch (e.g. session, tool, revision). */
  guard?: (phase: SwitchGuardPhase) => boolean
}

export interface DiscardQuestionOptions {
  /**
   * Whether replacing the current draft requires confirmation. May be broader
   * than `hasUnsavedChanges` (e.g. unsaved drafts, cleared history, redo steps).
   */
  hasProtectedSwitch?: boolean
  /**
   * Saves the current draft before switching. Must resolve to `true` only when
   * saving succeeded for the exact requested edit and revision.
   */
  onSaveBeforeSwitch?: () => Promise<boolean>
}

type PendingIntent<T> = { kind: 'close' } | { kind: 'switch'; request: DiscardSwitchRequest<T> }

/**
 * For any editor that can lose unsaved changes: closing or replacing it asks
 * first, and so does the browser before the page is reloaded or closed.
 * Closing offers keep/discard; replacing adds a third path to save first.
 */
export function useDiscardQuestion<T = void>(
  hasUnsavedChanges: boolean,
  close: () => void,
  options?: DiscardQuestionOptions,
) {
  const hasProtectedSwitch = options?.hasProtectedSwitch ?? hasUnsavedChanges
  const [intent, setIntent] = useState<PendingIntent<T> | null>(null)
  const [isResolvingSwitch, setIsResolvingSwitch] = useState(false)
  const intentRef = useRef<PendingIntent<T> | null>(null)
  const resolvingRef = useRef(false)
  const saveRef = useRef(options?.onSaveBeforeSwitch)
  const mounted = useIsMounted()

  useLayoutEffect(() => {
    saveRef.current = options?.onSaveBeforeSwitch
  }, [options?.onSaveBeforeSwitch])

  const setPendingIntent = useCallback((next: PendingIntent<T> | null) => {
    intentRef.current = next
    setIntent(next)
  }, [])

  useWarnBeforeUnload(hasUnsavedChanges)

  // The changes may have been saved while the question was open.
  useEffect(() => {
    const current = intentRef.current
    if (!current || resolvingRef.current) return
    if (current.kind === 'close' && !hasUnsavedChanges) {
      setPendingIntent(null)
    } else if (current.kind === 'switch' && !hasProtectedSwitch) {
      setPendingIntent(null)
      current.request.onCancel?.()
    }
  }, [hasUnsavedChanges, hasProtectedSwitch, setPendingIntent])

  const keep = useCallback(() => {
    if (resolvingRef.current) return
    const current = intentRef.current
    setPendingIntent(null)
    if (current?.kind === 'switch') current.request.onCancel?.()
  }, [setPendingIntent])

  const discard = useCallback(() => {
    if (resolvingRef.current) return
    const current = intentRef.current
    setPendingIntent(null)
    if (!current) return
    if (current.kind === 'close') {
      close()
      return
    }
    if (!current.request.guard || current.request.guard('discard')) {
      current.request.apply(current.request.target)
    } else {
      current.request.onCancel?.()
    }
  }, [close, setPendingIntent])

  const saveAndSwitch = useCallback(async () => {
    const current = intentRef.current
    const runSave = saveRef.current
    if (current?.kind !== 'switch' || resolvingRef.current || !runSave) return
    resolvingRef.current = true
    setIsResolvingSwitch(true)
    let saved = false
    try {
      saved = await runSave()
    } catch {
      saved = false
    } finally {
      resolvingRef.current = false
      if (mounted.current) {
        setIsResolvingSwitch(false)
        setPendingIntent(null)
      } else {
        intentRef.current = null
      }
    }
    if (!mounted.current) return
    if (saved && (!current.request.guard || current.request.guard('afterSave'))) {
      current.request.apply(current.request.target)
    } else {
      current.request.onCancel?.()
    }
  }, [mounted, setPendingIntent])

  const requestClose = useCallback(() => {
    if (intentRef.current || resolvingRef.current) return
    if (hasUnsavedChanges) setPendingIntent({ kind: 'close' })
    else close()
  }, [hasUnsavedChanges, close, setPendingIntent])

  const requestSwitch = useCallback(
    (request: DiscardSwitchRequest<T>): boolean => {
      if (intentRef.current || resolvingRef.current) return false
      if (request.guard && !request.guard('request')) {
        request.onCancel?.()
        return false
      }
      if (!hasProtectedSwitch) {
        request.apply(request.target)
        return true
      }
      setPendingIntent({ kind: 'switch', request })
      return true
    },
    [hasProtectedSwitch, setPendingIntent],
  )

  const cancelSwitch = useCallback(() => {
    const current = intentRef.current
    if (current?.kind !== 'switch' || resolvingRef.current) return
    setPendingIntent(null)
    current.request.onCancel?.()
  }, [setPendingIntent])

  const isAsking = intent !== null && !isResolvingSwitch
  const mode = isAsking ? intent.kind : null

  return {
    isAsking,
    mode,
    isResolvingSwitch,
    requestClose,
    requestSwitch,
    keep,
    discard,
    saveAndSwitch,
    cancelSwitch,
  }
}
