import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError } from '@/api/client'
import { dismissFusionCandidate, restoreFusionCandidate, type CasePair } from '@/api/importWizard'
import { invalidateOpenPairs } from '@/lib/fusionCacheInvalidation'
import { useToast } from '@/lib/toast'

type DismissedPair = CasePair & { dismissed_at: string }

const UNDO_TOASTS = 'fusion-pair-undo'

async function storeDismissals(pairs: CasePair[]) {
  const results = await Promise.allSettled(pairs.map(p => dismissFusionCandidate(p.activity_id_a, p.activity_id_b)))
  const saved: DismissedPair[] = []
  let failed = 0
  results.forEach((result, i) => {
    if (result.status === 'rejected') failed++
    else if (result.value?.dismissed_at) saved.push({ ...pairs[i], dismissed_at: result.value.dismissed_at })
  })
  return { saved, failed }
}

/** Only the server's displayed pairs, in their original orientation, belong
 * to this answer. Undo can start before the preceding reload finishes. */
export function useKeepSeparate() {
  const client = useQueryClient()
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  const [running, setRunning] = useState(0)

  async function save(write: () => Promise<void>) {
    setRunning(count => count + 1)
    try {
      await write()
      await invalidateOpenPairs(client)
    } finally {
      setRunning(count => count - 1)
    }
  }

  function restoreAction(pairs: DismissedPair[], label: string) {
    return { label, onClick: () => void save(() => restore(pairs)) }
  }

  async function restore(pairs: DismissedPair[]) {
    const retry: DismissedPair[] = []
    let changed = false
    // One after the other: the server handles only one per account at a time.
    for (const pair of pairs) {
      try {
        await restoreFusionCandidate(pair.activity_id_a, pair.activity_id_b, pair.dismissed_at)
      } catch (error) {
        if (error instanceof ApiError && (error.status === 409 || error.status === 404)) changed = true
        else retry.push(pair)
      }
    }

    // A later dismissal may finish before or after this request, even on a
    // new page. Its undo must neither replace these errors nor retry these pairs.
    const title = t('workshopOperations.fusionQueue.toasts.restoreFailedTitle')
    if (changed) addToast({ type: 'error', title, message: t('recordingCards.changed'), duration: 0 })
    if (!retry.length) return
    addToast({
      type: 'error',
      title,
      message:
        retry.length === pairs.length
          ? t('workshopOperations.fusionQueue.toasts.restoreFailedMessage')
          : t('recordingCards.partial', { count: retry.length, total: pairs.length }),
      duration: 0,
      action: restoreAction(retry, t('common.retry')),
    })
  }

  async function dismiss(pairs: CasePair[]) {
    const { saved, failed } = await storeDismissals(pairs)
    if (!saved.length && !failed) return
    if (saved.length) clearGroup(UNDO_TOASTS)
    const undo = saved.length ? restoreAction(saved, t('common.undo')) : undefined
    if (!failed) {
      addToast({
        type: 'info',
        title: t('workshopOperations.fusionQueue.toasts.dismissed'),
        duration: 8000,
        group: UNDO_TOASTS,
        action: undo,
      })
      return
    }
    addToast({
      type: 'error',
      title: t('workshopOperations.fusionQueue.toasts.dismissFailedTitle'),
      message:
        failed === pairs.length
          ? t('workshopOperations.fusionQueue.toasts.dismissFailedMessage')
          : t('recordingCards.partial', { count: failed, total: pairs.length }),
      duration: 0,
      // No group: saving the remaining pairs must not remove this undo.
      action: undo,
    })
  }

  return { isSaving: running > 0, keepSeparate: (pairs: CasePair[]) => save(() => dismiss(pairs)) }
}
