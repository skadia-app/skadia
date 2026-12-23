import { useCallback, useEffect, useState } from 'react'
import { useWarnBeforeUnload } from './useWarnBeforeUnload'

/**
 * For any editor that can lose unsaved changes: closing it asks first, and so
 * does the browser before the page is reloaded or closed. The dialog is up to
 * the editor; `keep` and `discard` are its answers.
 */
export function useDiscardQuestion(hasUnsavedChanges: boolean, close: () => void) {
  const [isAsking, setIsAsking] = useState(false)
  useWarnBeforeUnload(hasUnsavedChanges)
  // The changes may have been saved while the question was open.
  useEffect(() => {
    if (!hasUnsavedChanges) setIsAsking(false)
  }, [hasUnsavedChanges])

  const keep = useCallback(() => setIsAsking(false), [])
  const discard = useCallback(() => {
    setIsAsking(false)
    close()
  }, [close])
  const requestClose = useCallback(() => {
    if (hasUnsavedChanges) setIsAsking(true)
    else close()
  }, [hasUnsavedChanges, close])

  return { isAsking, requestClose, keep, discard }
}
