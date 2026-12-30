import { useRef, useLayoutEffect, type Dispatch, type FocusEvent, type RefObject, type SetStateAction } from 'react'
import { useTranslation } from 'react-i18next'
import { summarizeBatch } from '@/lib/activityUploadBatch'
import { clearFinished, type UploadState } from './uploadState'
import { BatchPanel, UploadAnnouncement, CANCEL_ENTRY_ATTRIBUTE } from './BatchPanel'
import { CheckIcon } from './icons'
import { DropZone } from './DropZone'
import { MediaSuccessPanel } from './MediaSuccessPanel'

interface UploadStateActions {
  onFiles: (files: File[]) => void
  onCancel: (index?: number) => void
  onClearFinished: () => void
  onReset: () => void
  onNavigate: (path: string) => void
  onGoToQueue: () => void
}

/**
 * Keeps keyboard focus in the view when the focused control disappears, because
 * its action removed it or because the upload went on.
 */
function useFocusFallback(viewRef: RefObject<HTMLElement | null>, uploadState: UploadState) {
  const focusedRef = useRef<HTMLElement | null>(null)
  useLayoutEffect(() => {
    const lost = focusedRef.current
    if (!lost || lost.isConnected) return
    focusedRef.current = null
    if (document.activeElement && document.activeElement !== document.body) return
    const view = viewRef.current
    // After cancelling one file, focus goes to the next one that can be cancelled.
    // A file that started on its own must not hand its key press to another file.
    const index = Number(lost.getAttribute(CANCEL_ENTRY_ATTRIBUTE) ?? -1)
    const cancelled = uploadState.type === 'batch' && uploadState.entries[index]?.state === 'cancelled'
    const buttons = cancelled
      ? Array.from(view?.querySelectorAll<HTMLElement>(`[${CANCEL_ENTRY_ATTRIBUTE}]`) ?? [])
      : []
    const next = buttons.find(button => Number(button.getAttribute(CANCEL_ENTRY_ATTRIBUTE)) > index)
    ;(next ?? buttons.at(-1) ?? view)?.focus()
  })
  return {
    onFocus: (event: FocusEvent<HTMLElement>) => {
      focusedRef.current = event.target
    },
    onBlur: (event: FocusEvent<HTMLElement>) => {
      // Leaving the window blurs the control as well but keeps it active.
      if (document.activeElement !== event.target) focusedRef.current = null
    },
  }
}

export function UploadStateView({
  setUploadState,
  ...props
}: {
  uploadState: UploadState
  setUploadState: Dispatch<SetStateAction<UploadState>>
} & Omit<UploadStateActions, 'onClearFinished' | 'onReset'>) {
  const viewRef = useRef<HTMLDivElement>(null)
  const focusHandlers = useFocusFallback(viewRef, props.uploadState)
  return (
    <div ref={viewRef} tabIndex={-1} className="focus:outline-none" {...focusHandlers}>
      <UploadAnnouncement state={props.uploadState} />
      <UploadStateContent
        {...props}
        onClearFinished={() => setUploadState(clearFinished)}
        onReset={() => setUploadState({ type: 'idle' })}
      />
    </div>
  )
}

function UploadStateContent({
  uploadState,
  onFiles,
  onCancel,
  onClearFinished,
  onReset,
  onNavigate,
  onGoToQueue,
}: { uploadState: UploadState } & UploadStateActions) {
  const { t } = useTranslation()
  const batchActions = { onCancel, onClearFinished, onOpenActivity: onNavigate }

  switch (uploadState.type) {
    case 'idle':
      return <DropZone onFiles={onFiles} disabled={false} />

    case 'batch':
      return (
        <div className="space-y-2">
          <BatchPanel entries={uploadState.entries} onReset={onReset} {...batchActions} />
          {/* While the batch runs, further picks and drops are appended to it. */}
          {!summarizeBatch(uploadState.entries).finished && <DropZone onFiles={onFiles} disabled={false} />}
        </div>
      )

    case 'success':
      return (
        <div className="flex items-center gap-2 rounded-lg border border-green-200 dark:border-green-800 bg-green-50 dark:bg-green-900/20 px-3 py-3 text-sm">
          <CheckIcon className="w-4 h-4 shrink-0 text-green-600 dark:text-green-400" />
          <span className="text-green-700 dark:text-green-300 font-medium">
            {uploadState.count === 0
              ? t('importHub.activityAlreadyExists')
              : t('importHub.activitiesImported', { count: uploadState.count })}
          </span>
          <button
            onClick={onReset}
            className="cursor-pointer ml-auto text-xs text-green-600 dark:text-green-400 hover:underline shrink-0"
          >
            {t('importHub.more')}
          </button>
        </div>
      )

    case 'media_success':
      return (
        <div className="space-y-2">
          {uploadState.activityEntries && <BatchPanel entries={uploadState.activityEntries} {...batchActions} />}
          <MediaSuccessPanel result={uploadState.result} onReset={onReset} onGoToQueue={onGoToQueue} />
        </div>
      )

    case 'error':
      return (
        <div className="space-y-2">
          <div className="rounded-lg border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-900/20 px-3 py-3 text-sm space-y-1.5">
            <p className="text-red-700 dark:text-red-300 font-medium line-clamp-2">{uploadState.message}</p>
            <button onClick={onReset} className="cursor-pointer text-xs text-red-600 dark:text-red-400 hover:underline">
              {t('importHub.retry')}
            </button>
          </div>
        </div>
      )
  }
}
