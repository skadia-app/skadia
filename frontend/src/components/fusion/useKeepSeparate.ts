import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { dismissFusionCandidate, restoreFusionCandidate } from '@/api/importWizard'
import { useToast } from '@/lib/toast'

/** The messages about the last pair that was kept separate. */
const UNDO_TOASTS = 'fusion-pair-undo'

/**
 * Keeps the two recordings of an open pair separate and offers undo for the
 * last pair. The message outlives the row and the page, and so does undo.
 * `isSaving` covers both while the page stays open: an undo that is clicked after
 * the page was left and opened again does not lock the rows of the new page. It
 * ends when a visible fusion queue has been reloaded, also when that failed:
 * before that it still lists the old state.
 */
export function useKeepSeparate() {
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  // A number, because undo can start while the answer is still being saved.
  const [running, setRunning] = useState(0)

  async function save(action: () => Promise<void>) {
    setRunning(count => count + 1)
    await action()
    setRunning(count => count - 1)
  }

  /** Ends with the reload of a visible queue. */
  function refresh() {
    queryClient.invalidateQueries({ queryKey: ['recording-groups-badge'] })
    return queryClient.invalidateQueries({ queryKey: ['fusion-queue'] })
  }

  async function restore(activityIdA: string, activityIdB: string) {
    try {
      await restoreFusionCandidate(activityIdA, activityIdB)
    } catch {
      // The message with undo closed on the click, so this one offers it again.
      addToast({
        type: 'error',
        title: t('workshopOperations.fusionQueue.toasts.restoreFailedTitle'),
        message: t('workshopOperations.fusionQueue.toasts.restoreFailedMessage'),
        duration: 0,
        group: UNDO_TOASTS,
        action: undoAction(activityIdA, activityIdB),
      })
      return
    }
    await refresh()
  }

  function undoAction(activityIdA: string, activityIdB: string) {
    return { label: t('common.undo'), onClick: () => void save(() => restore(activityIdA, activityIdB)) }
  }

  async function dismiss(activityIdA: string, activityIdB: string) {
    try {
      await dismissFusionCandidate(activityIdA, activityIdB)
      clearGroup(UNDO_TOASTS)
      addToast({
        type: 'info',
        title: t('workshopOperations.fusionQueue.toasts.dismissed'),
        duration: 8000,
        group: UNDO_TOASTS,
        action: undoAction(activityIdA, activityIdB),
      })
      await refresh()
    } catch {
      addToast({
        type: 'error',
        title: t('workshopOperations.fusionQueue.toasts.dismissFailedTitle'),
        message: t('workshopOperations.fusionQueue.toasts.dismissFailedMessage'),
        duration: 0,
      })
    }
  }

  return {
    isSaving: running > 0,
    keepSeparate: (activityIdA: string, activityIdB: string) => save(() => dismiss(activityIdA, activityIdB)),
  }
}
