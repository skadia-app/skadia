import { useState, useRef, useCallback, useEffect } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { uploadActivityPhoto } from '@/api/activityPhotos'
import { useToast } from '@/lib/toast'

export function useActivityPhotoDrop(activeActivityId: string) {
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  // Drag & drop photo upload — page-level
  const [isDraggingPhotos, setIsDraggingPhotos] = useState(false)
  const dragCounter = useRef(0)

  const handleDragEnter = useCallback((e: DragEvent) => {
    if (!e.dataTransfer?.types.includes('Files')) return
    dragCounter.current += 1
    if (dragCounter.current === 1) setIsDraggingPhotos(true)
  }, [])

  const handleDragLeave = useCallback(() => {
    if (dragCounter.current === 0) return
    dragCounter.current -= 1
    if (dragCounter.current === 0) setIsDraggingPhotos(false)
  }, [])

  const handleDragOver = useCallback((e: DragEvent) => {
    e.preventDefault()
  }, [])

  // Capture phase: only resets overlay state — fires before stopPropagation() in child components (e.g. ImportHub FileDropZone)
  const handleDropCapture = useCallback((_e: DragEvent) => {
    dragCounter.current = 0
    setIsDraggingPhotos(false)
  }, [])

  // Bubble phase: handles actual upload — stopped by ImportHub's stopPropagation(), so no double-upload
  const handleDrop = useCallback(
    (e: DragEvent) => {
      e.preventDefault()
      if (!activeActivityId) return
      const files = e.dataTransfer?.files
      if (!files || files.length === 0) return
      const imageFiles = Array.from(files).filter(f => f.type.startsWith('image/'))
      if (imageFiles.length === 0) return
      Promise.allSettled(imageFiles.map(f => uploadActivityPhoto(activeActivityId, f))).then(results => {
        queryClient.invalidateQueries({ queryKey: ['activity-photos', activeActivityId] })
        const duplicates = results.filter(r => r.status === 'fulfilled' && r.value.status === 'duplicate').length
        if (duplicates > 0) {
          addToast({
            type: 'warning',
            title: t('activityPhotos.toasts.duplicatesTitle', { count: duplicates }),
            message: t('activityPhotos.toasts.duplicatesMessage'),
          })
        }
      })
    },
    [activeActivityId, queryClient, t],
  )

  useEffect(() => {
    window.addEventListener('dragenter', handleDragEnter)
    window.addEventListener('dragleave', handleDragLeave)
    window.addEventListener('dragover', handleDragOver)
    window.addEventListener('drop', handleDropCapture, true)
    window.addEventListener('drop', handleDrop)
    return () => {
      window.removeEventListener('dragenter', handleDragEnter)
      window.removeEventListener('dragleave', handleDragLeave)
      window.removeEventListener('dragover', handleDragOver)
      window.removeEventListener('drop', handleDropCapture, true)
      window.removeEventListener('drop', handleDrop)
    }
  }, [handleDragEnter, handleDragLeave, handleDragOver, handleDropCapture, handleDrop])

  return isDraggingPhotos
}

export function ActivityPhotoDropOverlay({ visible }: { visible: boolean }) {
  const { t } = useTranslation()
  return (
    <>
      {/* Drag & drop overlay */}
      {visible && (
        <div className="fixed inset-0 z-50 bg-black/40 backdrop-blur-sm flex items-center justify-center pointer-events-none">
          <div className="flex flex-col items-center gap-4 text-white">
            <svg
              xmlns="http://www.w3.org/2000/svg"
              className="h-16 w-16 opacity-90"
              fill="none"
              viewBox="0 0 24 24"
              stroke="currentColor"
              strokeWidth={1.5}
            >
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                d="M2.25 15.75l5.159-5.159a2.25 2.25 0 013.182 0l5.159 5.159m-1.5-1.5l1.409-1.409a2.25 2.25 0 013.182 0l2.909 2.909M3 21h18M3.75 3h16.5A.75.75 0 0121 3.75v13.5a.75.75 0 01-.75.75H3.75A.75.75 0 013 17.25V3.75A.75.75 0 013.75 3z"
              />
            </svg>
            <span className="text-2xl font-semibold tracking-wide">{t('activityDetail.dropPhotos')}</span>
          </div>
        </div>
      )}
    </>
  )
}
