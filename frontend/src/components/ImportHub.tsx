import { useRef, useState, useEffect, useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { useWindowFileImport } from '@/hooks/useFileInput'
import { getHotfolderSettings } from '@/api/settings'
import { fetchImportQueueCount } from '@/api/importQueue'
import { FileIcon, UploadIcon } from './importHub/icons'
import { ImportHubMenu } from './importHub/ImportHubMenu'
import { UploadStateView } from './importHub/UploadStateView'
import { useImportHubUpload } from './importHub/useImportHubUpload'

export { getImportHubAcceptAttr, isIOSPlatform } from './importHub/files'

interface ImportUploadPanelProps {
  onGoToQueue: () => void
  onNavigate: (path: string) => void
}

export function ImportUploadPanel({ onGoToQueue, onNavigate }: ImportUploadPanelProps) {
  const { refetch: refetchQueueCount } = useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    enabled: false,
    retry: false,
  })

  const { uploadState, setUploadState, handleFiles, cancelUploads } = useImportHubUpload(refetchQueueCount)

  return (
    <div className="space-y-2">
      <UploadStateView
        uploadState={uploadState}
        setUploadState={setUploadState}
        onFiles={handleFiles}
        onCancel={cancelUploads}
        onNavigate={onNavigate}
        onGoToQueue={onGoToQueue}
      />
    </div>
  )
}

export default function ImportHub() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const [open, setOpen] = useState(false)
  const containerRef = useRef<HTMLDivElement>(null)

  // Queue count badge
  const { data: queueCount = 0, refetch: refetchQueueCount } = useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    staleTime: 60_000,
    retry: false,
  })

  const { uploadState, setUploadState, handleFiles, cancelUploads } = useImportHubUpload(refetchQueueCount)

  const hotfolder = useQuery({
    queryKey: ['hotfolder-settings'],
    queryFn: getHotfolderSettings,
    enabled: open,
    retry: false,
  })
  const hotfolderEnabled = hotfolder.isPending ? null : !!hotfolder.data?.hotfolder_active

  // Close on click outside
  useEffect(() => {
    if (!open) return
    function onPointerDown(e: PointerEvent) {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false)
      }
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [open])

  useEscapeKey(() => setOpen(false), open)

  const openForDrop = useCallback(() => setOpen(true), [])
  useWindowFileImport(openForDrop, handleFiles)

  function handleGoToQueue() {
    setOpen(false)
    navigate('/imports?view=review')
  }

  function handleNavigateAndClose(path: string) {
    setOpen(false)
    navigate(path)
  }

  return (
    <div ref={containerRef} data-file-import="" className="relative">
      {/* Trigger button */}
      <button
        onClick={() => setOpen(v => !v)}
        aria-label={t('importHub.openHub')}
        className={`cursor-pointer relative flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium transition-colors
          ${
            open
              ? 'bg-accent-DEFAULT text-white'
              : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800'
          }`}
      >
        <UploadIcon className="w-4 h-4 shrink-0" />
        <span className="hidden sm:inline">{t('importHub.upload')}</span>
        {queueCount > 0 && (
          <span className="absolute -top-1 -right-1 flex items-center justify-center w-4 h-4 rounded-full bg-orange-500 text-white text-[10px] font-bold leading-none">
            {queueCount > 9 ? '9+' : queueCount}
          </span>
        )}
      </button>

      {/* Popover */}
      {open && (
        <div
          className="absolute right-0 top-full mt-2 w-80 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 shadow-xl z-50 overflow-hidden"
          role="dialog"
          aria-label={t('importHub.dialogLabel')}
        >
          {/* Header */}
          <div className="px-4 pt-3 pb-2 border-b border-neutral-100 dark:border-neutral-800 flex items-center justify-between">
            <h2 className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">{t('importHub.upload')}</h2>
            {queueCount > 0 && (
              <button
                onClick={handleGoToQueue}
                className="cursor-pointer flex items-center gap-1 text-xs text-orange-600 dark:text-orange-400 hover:underline"
              >
                <span className="w-1.5 h-1.5 rounded-full bg-orange-500 inline-block" />
                {t('importHub.toReview', { count: queueCount })}
              </button>
            )}
          </div>

          <div className="p-4 space-y-4">
            {/* Section 1: Direct file upload */}
            <div className="space-y-2">
              <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
                <FileIcon className="w-3.5 h-3.5" />
                {t('importHub.uploadFile')}
              </div>

              <UploadStateView
                uploadState={uploadState}
                setUploadState={setUploadState}
                onFiles={handleFiles}
                onCancel={cancelUploads}
                onNavigate={handleNavigateAndClose}
                onGoToQueue={handleGoToQueue}
              />
            </div>

            <ImportHubMenu hotfolderEnabled={hotfolderEnabled} onNavigate={handleNavigateAndClose} />
          </div>
        </div>
      )}
    </div>
  )
}
