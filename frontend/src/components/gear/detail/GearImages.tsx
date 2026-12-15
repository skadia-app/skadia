import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { downloadGearDocumentBlob } from '@/api/gear'
import type { GearDocument } from '@/api/types'
import { Spinner } from '@/components/ui/Spinner'

export function ImageLightbox({
  images,
  currentIndex,
  onClose,
  onChange,
}: {
  images: GearDocument[]
  currentIndex: number
  onClose: () => void
  onChange: (idx: number) => void
}) {
  const doc = images[currentIndex]

  useEffect(() => {
    const handleKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
      if (e.key === 'ArrowLeft' && currentIndex > 0) onChange(currentIndex - 1)
      if (e.key === 'ArrowRight' && currentIndex < images.length - 1) onChange(currentIndex + 1)
    }
    window.addEventListener('keydown', handleKey)
    return () => window.removeEventListener('keydown', handleKey)
  }, [currentIndex, images.length, onClose, onChange])

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/80" onClick={onClose}>
      <button
        onClick={onClose}
        className="absolute top-4 right-4 w-10 h-10 rounded-full bg-white/10 text-white text-xl flex items-center justify-center hover:bg-white/20 transition-colors cursor-pointer z-10"
      >
        X
      </button>

      {currentIndex > 0 && (
        <button
          onClick={e => {
            e.stopPropagation()
            onChange(currentIndex - 1)
          }}
          className="absolute left-4 top-1/2 -translate-y-1/2 w-10 h-10 rounded-full bg-white/10 text-white text-xl flex items-center justify-center hover:bg-white/20 transition-colors cursor-pointer z-10"
        >
          &#8249;
        </button>
      )}

      {currentIndex < images.length - 1 && (
        <button
          onClick={e => {
            e.stopPropagation()
            onChange(currentIndex + 1)
          }}
          className="absolute right-4 top-1/2 -translate-y-1/2 w-10 h-10 rounded-full bg-white/10 text-white text-xl flex items-center justify-center hover:bg-white/20 transition-colors cursor-pointer z-10"
        >
          &#8250;
        </button>
      )}

      <AuthenticatedGearImage
        key={doc.id}
        docId={doc.id}
        className="max-h-[90vh] max-w-[90vw] object-contain rounded-lg"
        alt={doc.title ?? doc.original_filename}
      />

      {images.length > 1 && (
        <div className="absolute bottom-4 text-sm text-white/60">
          {currentIndex + 1} / {images.length}
        </div>
      )}
    </div>
  )
}

/** Renders a gear document image using an authenticated fetch (Blob URL). */
export function AuthenticatedGearImage({ docId, className, alt }: { docId: string; className?: string; alt?: string }) {
  const { t } = useTranslation()
  const [blobUrl, setBlobUrl] = useState<string | null>(null)
  const [error, setError] = useState(false)

  useEffect(() => {
    let url: string | null = null
    let disposed = false
    downloadGearDocumentBlob(docId)
      .then(u => {
        if (disposed) {
          URL.revokeObjectURL(u)
          return
        }
        url = u
        setBlobUrl(u)
      })
      .catch(() => {
        if (!disposed) setError(true)
      })
    return () => {
      disposed = true
      if (url) URL.revokeObjectURL(url)
    }
  }, [docId])

  if (error) {
    return (
      <div
        className={`flex items-center justify-center bg-neutral-100 dark:bg-neutral-800 text-neutral-400 text-xs ${className ?? ''}`}
      >
        {t('gearPages.common.error')}
      </div>
    )
  }
  if (!blobUrl) {
    return (
      <div className={`flex items-center justify-center bg-neutral-100 dark:bg-neutral-800 ${className ?? ''}`}>
        <Spinner className="h-5 w-5 text-neutral-300" />
      </div>
    )
  }
  return <img src={blobUrl} alt={alt ?? ''} className={className} />
}
