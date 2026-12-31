import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { reprocessActivity, startRecomputeAll, type RecomputeStartResult } from '@/api/activities'
import { ModalShell } from '@/components/ui/ModalShell'
import { useCapabilities } from '@/hooks/useCapabilities'
import {
  availableReprocessScopeKeys,
  DEFAULT_SCOPES,
  toBackendScope,
  toggleScopeKey,
  type AnyReprocessKey,
} from '@/lib/reprocessScopes'
import { getRecomputeStartErrorText } from '@/lib/taskLabels'
import { ScopeCheckboxList, skippedScopesToast } from '@/components/ScopeCheckboxList'
import { useOptionalToast } from '@/lib/toast'

interface Props {
  /** IDs to recompute. Pass a single-element array for detail page use. */
  activityIds: string[]
  onClose: () => void
  /** Called after successful recompute (e.g. to invalidate queries). */
  onSuccess?: () => void
}

type Mode = 'all' | 'scoped'

export default function RecomputeModal({ activityIds, onClose, onSuccess }: Props) {
  const { t } = useTranslation()
  const [mode, setMode] = useState<Mode>('all')
  const [selected, setSelected] = useState<Set<AnyReprocessKey>>(new Set(DEFAULT_SCOPES))
  const [state, setState] = useState<'idle' | 'loading' | 'success' | 'busy' | 'error'>('idle')
  const [errorText, setErrorText] = useState<string | null>(null)
  const queryClient = useQueryClient()
  const toast = useOptionalToast()
  const { data: capabilities } = useCapabilities()

  // What the server can recompute here. Without capabilities it answers with
  // the reason it refuses.
  const availableKeys = capabilities ? availableReprocessScopeKeys(capabilities) : undefined

  function requestedScope(): string[] | undefined {
    // Without a scope the server decides what "everything" is.
    return mode === 'scoped' ? toBackendScope(selected, availableKeys) : undefined
  }

  const mutation = useMutation({
    // One activity goes through its own recompute (it also runs while a bulk
    // recompute of the user waits or runs); several start the user's
    // background recompute (/activities/recompute-all, handler/recompute.go).
    // Both accept the full reprocess vocabulary including 'lifts' and stream
    // modules. Do NOT redirect this scope set to /activities/re-enrich —
    // re_enrich rejects 'lifts' because it requires the Stage-1 FIT reparse.
    mutationFn: async (): Promise<RecomputeStartResult | { status: 'started' }> => {
      const scope = requestedScope()
      if (activityIds.length === 1) {
        const started = await reprocessActivity(activityIds[0], scope)
        if ('job_id' in started) {
          const notice = skippedScopesToast(t('activityActions.recomputeAll'), started.skipped_scopes)
          if (notice) toast?.addToast(notice)
        }
        return { status: 'started' }
      }
      return startRecomputeAll({ ids: activityIds, scope })
    },
    onMutate: () => {
      setState('loading')
      setErrorText(null)
    },
    onSuccess: result => {
      if (result.status === 'already_running') {
        // One bulk recompute per user at a time; these activities were not queued.
        setState('busy')
        return
      }
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      activityIds.forEach(id => {
        queryClient.invalidateQueries({ queryKey: ['activity', id] })
        queryClient.invalidateQueries({ queryKey: ['activity-streams', id] })
        queryClient.invalidateQueries({ queryKey: ['activity-track', id] })
        queryClient.invalidateQueries({ queryKey: ['activity-sensors', id] })
        queryClient.invalidateQueries({ queryKey: ['activity-track-summary', id] })
      })
      setState('success')
      onSuccess?.()
      setTimeout(() => {
        setState('idle')
        onClose()
      }, 1500)
    },
    onError: err => {
      setErrorText(getRecomputeStartErrorText(err))
      setState('error')
    },
  })

  function toggleScope(scope: AnyReprocessKey) {
    setSelected(prev => toggleScopeKey(prev, scope))
  }

  const count = activityIds.length
  const label = t('reprocessModal.activityCount', { count })
  const reprocessesTags = mode === 'all' || selected.has('tags')

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-sm"
      className="bg-white dark:bg-neutral-900 rounded-2xl shadow-2xl border border-neutral-200 dark:border-neutral-800 space-y-5"
    >
      <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
        {t('reprocessModal.recomputeTitle', { label })}
      </h2>

      {/* Mode selector */}
      <div className="space-y-2">
        <label className="flex items-center gap-3 cursor-pointer group">
          <input
            type="radio"
            checked={mode === 'all'}
            onChange={() => setMode('all')}
            className="accent-accent-DEFAULT"
          />
          <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('activityActions.recomputeAll')}</span>
        </label>
        <label className="flex items-center gap-3 cursor-pointer group">
          <input
            type="radio"
            checked={mode === 'scoped'}
            onChange={() => setMode('scoped')}
            className="accent-accent-DEFAULT"
          />
          <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('activityActions.selectDetails')}</span>
        </label>
      </div>

      {/* Scope checkboxes */}
      {mode === 'scoped' && (
        <div className="ml-7 border-l-2 border-neutral-100 dark:border-neutral-800 pl-4">
          <ScopeCheckboxList selected={selected} onToggle={toggleScope} layout="vertical" capabilities={capabilities} />
        </div>
      )}

      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {t('reprocessModal.preservation')}
        {reprocessesTags ? t('reprocessModal.tagsReprocessed') : t('reprocessModal.tagsPreserved')}
      </p>

      {/* State feedback */}
      {state === 'error' && (
        <p role="alert" className="text-sm text-red-500">
          {errorText ?? t('reprocessModal.recomputeError')}
        </p>
      )}
      {state === 'success' && (
        <p className="text-sm text-green-600 dark:text-green-400">{t('reprocessModal.started')}</p>
      )}
      {state === 'busy' && (
        <p
          role="alert"
          className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
        >
          {t('workshopOperations.reprocess.toasts.alreadyRunningMessage')}
        </p>
      )}

      {/* Buttons */}
      <div className="flex justify-end gap-3 pt-1">
        <button
          onClick={onClose}
          disabled={state === 'loading'}
          className="px-4 py-2 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {t('common.cancel')}
        </button>
        <button
          onClick={() => mutation.mutate()}
          disabled={state === 'loading' || (mode === 'scoped' && toBackendScope(selected, availableKeys).length === 0)}
          className="px-4 py-2 text-sm rounded-lg bg-accent-DEFAULT hover:bg-accent-600 text-white font-medium disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {state === 'loading' ? t('reprocessModal.running') : t('reprocessModal.recompute')}
        </button>
      </div>
    </ModalShell>
  )
}
