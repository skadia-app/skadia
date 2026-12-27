import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { dismissFusionCandidate, restoreFusionCandidate, type CasePair } from '@/api/importWizard'
import { invalidateOpenPairs } from '@/lib/fusionCacheInvalidation'
import { useToast } from '@/lib/toast'

const UNDO_TOASTS = 'fusion-pair-undo'

/** Only the server's displayed pairs, in their original orientation, belong
 * to this answer. Undo can start before the preceding reload finishes. */
export function useKeepSeparate() {
  const client = useQueryClient()
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  const [running, setRunning] = useState(0)

  function undoAction(pairs: CasePair[]) {
    return { label: t('common.undo'), onClick: () => void save(pairs, true) }
  }

  function reportFailure(undo: boolean, failed: CasePair[], saved: CasePair[]) {
    const title = undo
      ? t('workshopOperations.fusionQueue.toasts.restoreFailedTitle')
      : t('workshopOperations.fusionQueue.toasts.dismissFailedTitle')
    const message = undo
      ? t('workshopOperations.fusionQueue.toasts.restoreFailedMessage')
      : t('workshopOperations.fusionQueue.toasts.dismissFailedMessage')
    // After a partial dismissal undo the saved pairs. After a partial
    // restore only the pairs still dismissed need another attempt.
    const dismissed = undo ? failed : saved
    addToast({
      type: 'error',
      title,
      message: saved.length
        ? t('recordingCards.partial', { count: failed.length, total: failed.length + saved.length })
        : message,
      duration: 0,
      group: UNDO_TOASTS,
      action: dismissed.length ? undoAction(dismissed) : undefined,
    })
  }

  async function save(pairs: CasePair[], undo: boolean) {
    setRunning(count => count + 1)
    try {
      const write = undo ? restoreFusionCandidate : dismissFusionCandidate
      const results = await Promise.allSettled(pairs.map(p => write(p.activity_id_a, p.activity_id_b)))
      const failed = pairs.filter((_, i) => results[i].status === 'rejected')
      const saved = pairs.filter((_, i) => results[i].status === 'fulfilled')
      if (!undo && saved.length) clearGroup(UNDO_TOASTS)
      if (failed.length) {
        reportFailure(undo, failed, saved)
      } else if (!undo) {
        addToast({
          type: 'info',
          title: t('workshopOperations.fusionQueue.toasts.dismissed'),
          duration: 8000,
          group: UNDO_TOASTS,
          action: undoAction(pairs),
        })
      }
      await invalidateOpenPairs(client)
    } finally {
      setRunning(count => count - 1)
    }
  }

  return { isSaving: running > 0, keepSeparate: (pairs: CasePair[]) => save(pairs, false) }
}
