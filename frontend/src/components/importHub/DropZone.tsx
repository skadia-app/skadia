import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useFileInput } from '@/hooks/useFileInput'
import { DESKTOP_UPLOAD_ACCEPT_ATTR } from './files'
import { UploadIcon } from './icons'

interface DropZoneProps {
  onFiles: (files: File[]) => void
  disabled: boolean
}

export function DropZone({ onFiles, disabled }: DropZoneProps) {
  const { t } = useTranslation()
  const [dragging, setDragging] = useState(false)
  const { choose, input } = useFileInput(DESKTOP_UPLOAD_ACCEPT_ATTR, true, onFiles)

  function handleDragOver(e: React.DragEvent) {
    e.preventDefault()
    if (!disabled) setDragging(true)
  }

  function handleDragLeave() {
    setDragging(false)
  }

  function handleDrop(e: React.DragEvent) {
    e.preventDefault()
    e.stopPropagation()
    setDragging(false)
    if (disabled) return
    const files = Array.from(e.dataTransfer.files)
    if (files.length > 0) onFiles(files)
  }

  return (
    <button
      type="button"
      onClick={() => !disabled && choose()}
      onDragOver={handleDragOver}
      onDragLeave={handleDragLeave}
      onDrop={handleDrop}
      disabled={disabled}
      className={`w-full rounded-lg border-2 border-dashed px-4 py-4 text-center transition-colors cursor-pointer focus:outline-none
        ${
          dragging
            ? 'border-accent-DEFAULT bg-accent-DEFAULT/10'
            : 'border-neutral-300 dark:border-neutral-700 hover:border-accent-DEFAULT hover:bg-neutral-50 dark:hover:bg-neutral-800/50'
        }
        ${disabled ? 'opacity-50 cursor-not-allowed' : ''}
      `}
    >
      <input {...input} className="hidden" disabled={disabled} />
      <UploadIcon className="w-5 h-5 mx-auto mb-1 text-neutral-400" />
      <p className="text-xs font-medium text-neutral-600 dark:text-neutral-300">{t('importHub.dropZone.formats')}</p>
      <p className="text-[11px] text-neutral-400 mt-0.5">{t('importHub.dropZone.hint')}</p>
    </button>
  )
}
