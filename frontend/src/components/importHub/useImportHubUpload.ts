import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { cancelWaitingEntries } from '@/lib/activityUploadBatch'
import { invalidateOpenPairs } from '@/lib/fusionCacheInvalidation'
import { invalidateImportedActivities } from '@/lib/importedActivitiesInvalidation'
import { invalidateImportReview } from '@/lib/importReviewInvalidation'
import type { UploadState } from './uploadState'
import {
  appendToRun,
  createUploadRun,
  finishedUploadState,
  processNextUpload,
  type RunEntry,
  type UploadRun,
} from './uploadRun'

/** What a file left behind when it brought something new: an activity, changed values or health data. */
const STORED_STATES: ReadonlySet<string> = new Set(['imported', 'updated', 'processed'])

export function useImportHubUpload() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [uploadState, setUploadState] = useState<UploadState>({ type: 'idle' })
  const runRef = useRef<UploadRun | null>(null)
  const successTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  // The run state is local to this hook instance. Leaving the page aborts the
  // remaining requests instead of letting an invisible run continue (and a
  // remounted panel start a parallel one). The server finishes a file it has
  // already accepted, so an aborted in-flight file may still be imported.
  const abortRef = useRef<AbortController | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    abortRef.current = controller
    return () => {
      controller.abort()
      clearTimeout(successTimerRef.current)
    }
  }, [])

  const finishRun = useCallback(
    (run: UploadRun) => {
      const finished = finishedUploadState(run, t)
      setUploadState(finished)
      if (finished.type === 'success') {
        successTimerRef.current = setTimeout(
          () => setUploadState(prev => (prev.type === 'success' ? { type: 'idle' } : prev)),
          4000,
        )
      }
    },
    [t],
  )

  const handleFiles = useCallback(
    async (files: File[]) => {
      if (files.length === 0) return

      const active = runRef.current
      if (active) {
        appendToRun(active, files)
        setUploadState({ type: 'batch', entries: active.entries })
        return
      }

      clearTimeout(successTimerRef.current)
      abortRef.current ??= new AbortController()
      const { signal } = abortRef.current
      const run = createUploadRun()
      appendToRun(run, files)
      runRef.current = run
      const update = (change: (entry: RunEntry, index: number) => RunEntry) => {
        run.entries = run.entries.map(change)
        setUploadState({ type: 'batch', entries: run.entries })
      }

      try {
        for (;;) {
          if (signal.aborted) return
          const next = processNextUpload(run, signal, update, () => invalidateImportReview(queryClient))
          if (!next) break
          await next
        }

        // Nothing is left to send and no await separates this check from the
        // final state, so a later drop cannot slip in between.
        finishRun(run)
      } finally {
        // Photos and documents have refreshed the review list on their own.
        if (run.entries.some(entry => STORED_STATES.has(entry.state))) invalidateImportedActivities(queryClient)
        if (run.entries.some(entry => entry.state === 'imported')) void invalidateOpenPairs(queryClient)
        runRef.current = null
      }
    },
    [finishRun, queryClient],
  )

  const cancelUploads = useCallback((index?: number) => {
    const run = runRef.current
    if (!run) return
    run.entries = cancelWaitingEntries(run.entries, index)
    setUploadState({ type: 'batch', entries: run.entries })
  }, [])

  return { uploadState, setUploadState, handleFiles, cancelUploads }
}
