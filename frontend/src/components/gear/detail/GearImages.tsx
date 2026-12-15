import { useState, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  fetchGearDocuments,
  uploadGearDocument,
  deleteGearDocument,
  downloadGearDocumentBlob,
  uploadComponentDocument,
  listComponentDocuments,
} from '@/api/gear'
import type { GearDocument } from '@/api/types'
import { useModal } from '@/lib/modal'
import { Spinner } from '@/components/ui/Spinner'

function useGearImages(owner: 'gear' | 'component', id: string) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { openModal } = useModal()
  const [lightboxIdx, setLightboxIdx] = useState<number | null>(null)
  const { queryKey, queryFn, upload } =
    owner === 'gear'
      ? {
          queryKey: ['gear-documents', id],
          queryFn: () => fetchGearDocuments(id),
          upload: (file: File) => uploadGearDocument(id, file),
        }
      : {
          queryKey: ['component-documents', id],
          queryFn: () => listComponentDocuments(id),
          upload: (file: File) => uploadComponentDocument(id, file),
        }
  const { data: documents = [] } = useQuery({ queryKey, queryFn, enabled: !!id })
  const images = documents.filter(doc => doc.content_type.startsWith('image/'))
  const uploadMutation = useMutation({
    mutationFn: upload,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey })
    },
  })
  const deleteMutation = useMutation({
    mutationFn: (docId: string) => deleteGearDocument(docId),
    onSuccess: () => queryClient.invalidateQueries({ queryKey }),
  })

  function handleFiles(files: FileList | null) {
    if (files?.length) uploadMutation.mutate(files[0])
  }

  function handleDelete(docId: string, e: React.MouseEvent) {
    e.stopPropagation()
    openModal({
      title: t('gearPages.images.deleteTitle'),
      message: t('gearPages.images.deleteMessage'),
      buttons: [
        { label: t('gearPages.actions.cancel'), variant: 'default', onClick: () => {} },
        { label: t('gearPages.actions.delete'), variant: 'destructive', onClick: () => deleteMutation.mutate(docId) },
      ],
    })
  }

  const lightbox = lightboxIdx !== null && images[lightboxIdx] && (
    <ImageLightbox
      images={images}
      currentIndex={lightboxIdx}
      onClose={() => setLightboxIdx(null)}
      onChange={setLightboxIdx}
    />
  )
  return {
    images,
    uploading: uploadMutation.isPending,
    uploadError: uploadMutation.error,
    handleFiles,
    handleDelete,
    setLightboxIdx,
    lightbox,
  }
}

export function ComponentImagesSection({ componentId }: { componentId: string }) {
  const { t } = useTranslation()

  const { images, uploading, handleFiles, handleDelete, setLightboxIdx, lightbox } = useGearImages(
    'component',
    componentId,
  )
  const fileInput = (
    <input
      type="file"
      accept="image/*"
      className="hidden"
      onChange={e => handleFiles(e.target.files)}
      disabled={uploading}
    />
  )
  if (images.length === 0 && !uploading) {
    return (
      <label className="text-xs text-neutral-400 hover:text-accent-DEFAULT cursor-pointer transition-colors">
        {t('gearPages.images.addPhotoShort')}
        {fileInput}
      </label>
    )
  }

  return (
    <div className="mt-2">
      <div className="flex items-center gap-2 flex-wrap">
        {images.map((doc, idx) => (
          <div
            key={doc.id}
            className="relative group w-16 h-16 rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 cursor-pointer"
            onClick={() => setLightboxIdx(idx)}
          >
            <AuthenticatedGearImage
              docId={doc.id}
              className="w-full h-full object-cover transition-transform group-hover:scale-105"
              alt={doc.title ?? doc.original_filename}
            />
            <div className="absolute inset-0 flex items-center justify-center opacity-0 group-hover:opacity-100 transition-opacity bg-black/30">
              <svg className="w-5 h-5 text-white" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                <path
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  d="M21 21l-4.35-4.35M11 19a8 8 0 100-16 8 8 0 000 16z"
                />
                <path strokeLinecap="round" strokeLinejoin="round" d="M11 8v6M8 11h6" />
              </svg>
            </div>
            <button
              onClick={e => handleDelete(doc.id, e)}
              className="absolute top-0.5 right-0.5 w-5 h-5 rounded-full bg-black/60 text-white text-xs flex items-center justify-center opacity-0 group-hover:opacity-100 transition-opacity cursor-pointer"
            >
              ×
            </button>
          </div>
        ))}
        <label className="w-16 h-16 rounded-lg border-2 border-dashed border-neutral-200 dark:border-neutral-700 flex items-center justify-center cursor-pointer hover:border-accent-400 transition-colors text-neutral-400 hover:text-accent-DEFAULT">
          {uploading ? <Spinner /> : <span className="text-lg">+</span>}
          {fileInput}
        </label>
      </div>

      {lightbox}
    </div>
  )
}

export function GearImagesSection({ gearId }: { gearId: string }) {
  const { t } = useTranslation()
  const { images, uploading, uploadError, handleFiles, handleDelete, setLightboxIdx, lightbox } = useGearImages(
    'gear',
    gearId,
  )
  const [dragOver, setDragOver] = useState(false)

  function handleDrop(e: React.DragEvent) {
    e.preventDefault()
    setDragOver(false)
    handleFiles(e.dataTransfer.files)
  }

  return (
    <div>
      <div className="flex items-center justify-between mb-3">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">{t('gearPages.images.title')}</h2>
        <label className="px-3 py-1.5 rounded-lg text-sm font-medium text-accent-600 dark:text-orange-400 hover:bg-orange-50 dark:hover:bg-orange-900/20 transition-colors cursor-pointer">
          {t('gearPages.images.addPhoto')}
          <input
            type="file"
            accept="image/*"
            className="hidden"
            onChange={e => handleFiles(e.target.files)}
            disabled={uploading}
          />
        </label>
      </div>

      {/* Drop zone + gallery */}
      <div
        onDragOver={e => {
          e.preventDefault()
          setDragOver(true)
        }}
        onDragLeave={() => setDragOver(false)}
        onDrop={handleDrop}
        className={`rounded-xl border-2 border-dashed transition-colors p-3 ${
          dragOver
            ? 'border-accent-400 bg-orange-50 dark:bg-orange-900/10'
            : 'border-neutral-200 dark:border-neutral-800'
        }`}
      >
        {uploading && (
          <div className="flex items-center justify-center py-4 text-sm text-neutral-400">
            <Spinner className="h-5 w-5 mr-2 text-accent-DEFAULT" />
            {t('gearPages.images.uploading')}
          </div>
        )}

        {images.length > 0 ? (
          <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 gap-3">
            {images.map((doc, idx) => (
              <div
                key={doc.id}
                className="relative group aspect-square rounded-lg overflow-hidden cursor-pointer"
                onClick={() => setLightboxIdx(idx)}
              >
                <AuthenticatedGearImage
                  docId={doc.id}
                  className="w-full h-full object-cover"
                  alt={doc.title ?? doc.original_filename}
                />
                <button
                  onClick={e => handleDelete(doc.id, e)}
                  className="absolute top-1 right-1 w-6 h-6 rounded-full bg-black/60 text-white text-xs flex items-center justify-center opacity-0 group-hover:opacity-100 transition-opacity cursor-pointer"
                >
                  X
                </button>
              </div>
            ))}
          </div>
        ) : !uploading ? (
          <div className="text-center py-8 text-sm text-neutral-400">{t('gearPages.images.empty')}</div>
        ) : null}
      </div>

      {uploadError != null && (
        <p className="text-sm text-rose-500 mt-2">
          {t('gearPages.images.uploadFailed', {
            message: uploadError instanceof Error ? uploadError.message : t('gearPages.common.unknown'),
          })}
        </p>
      )}

      {lightbox}
    </div>
  )
}

function ImageLightbox({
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
function AuthenticatedGearImage({ docId, className, alt }: { docId: string; className?: string; alt?: string }) {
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
