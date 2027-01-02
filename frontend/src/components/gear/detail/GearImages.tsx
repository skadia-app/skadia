import { useState, useEffect, useRef } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import {
  uploadGearDocument,
  deleteGearDocument,
  downloadGearDocumentBlob,
  uploadComponentDocument,
  type GearImageSize,
} from '@/api/gear'
import { gearCard, gearCardHeader, gearCardTitle } from './gearCard'
import type { GearDocument } from '@/api/types'
import { checkedDocument, uploadFailure } from '@/lib/documentUpload'
import { useModal } from '@/lib/modal'
import { Spinner } from '@/components/ui/Spinner'
import { useComponentDocuments, useDocumentRefresh, useGearDocuments } from '../useDocuments'

/** Shown on hover; without a mouse and while focused it stays visible. */
function DeletePhotoButton({
  image,
  className,
  onClick,
}: {
  image: GearDocument
  className: string
  onClick: () => void
}) {
  const { t } = useTranslation()
  return (
    <button
      type="button"
      aria-label={t('gearPages.images.delete', { name: image.title ?? image.original_filename })}
      onClick={onClick}
      className={`absolute ${className} flex cursor-pointer items-center justify-center rounded-full bg-black/60 text-white opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT pointer-coarse:opacity-100`}
    >
      <X className="size-3.5" aria-hidden="true" />
    </button>
  )
}

function useGearImages(owner: 'gear' | 'component', id: string) {
  const { t } = useTranslation()
  const { openModal } = useModal()
  const [lightboxIdx, setLightboxIdx] = useState<number | null>(null)
  const gearDocuments = useGearDocuments(id, { enabled: owner === 'gear' })
  const componentDocuments = useComponentDocuments(id, { enabled: owner === 'component' })
  const { data: documents = [] } = owner === 'gear' ? gearDocuments : componentDocuments
  const refresh = useDocumentRefresh()
  const images = documents.filter(doc => doc.content_type.startsWith('image/'))
  const uploadMutation = useMutation({
    mutationFn: async (file: File) =>
      owner === 'gear'
        ? uploadGearDocument(id, checkedDocument(file))
        : uploadComponentDocument(id, checkedDocument(file)),
    onSuccess: refresh,
  })
  const deleteMutation = useMutation({
    mutationFn: (docId: string) => deleteGearDocument(docId),
    onSuccess: refresh,
  })

  function handleFiles(files: FileList | null) {
    if (files?.length) uploadMutation.mutate(files[0])
  }

  function handleDelete(docId: string) {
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
    errors: <PhotoErrors upload={uploadMutation.error} deletion={deleteMutation.isError} />,
    handleFiles,
    handleDelete,
    setLightboxIdx,
    lightbox,
  }
}

function PhotoErrors({ upload, deletion }: { upload: Error | null; deletion: boolean }) {
  const { t } = useTranslation()
  if (!upload && !deletion) return null
  return (
    <div role="alert" className="mt-2 text-sm text-rose-700 dark:text-rose-300">
      {upload && <p>{uploadFailure(upload, t, t('gearPages.images.uploadFailed', { message: upload.message }))}</p>}
      {deletion && <p>{t('gearPages.images.deleteFailed')}</p>}
    </div>
  )
}

/** A photo in a list; it opens in full size. */
function PhotoButton({
  image,
  imageClassName,
  onClick,
}: {
  image: GearDocument
  imageClassName: string
  onClick: () => void
}) {
  const { t } = useTranslation()
  const name = image.title ?? image.original_filename
  return (
    <button
      type="button"
      aria-label={t('gearPages.images.open', { name })}
      onClick={onClick}
      className="block size-full cursor-pointer rounded-lg focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-DEFAULT"
    >
      <AuthenticatedGearImage docId={image.id} size="card" className={imageClassName} alt="" />
    </button>
  )
}

export function ComponentImagesSection({
  componentId,
  addClassName = 'text-xs text-neutral-400 hover:text-accent-DEFAULT cursor-pointer transition-colors',
}: {
  componentId: string
  /** The look of the upload control while the part has no photo. */
  addClassName?: string
}) {
  const { t } = useTranslation()

  const { images, uploading, errors, handleFiles, handleDelete, setLightboxIdx, lightbox } = useGearImages(
    'component',
    componentId,
  )
  const fileInput = (
    <input
      type="file"
      accept="image/*"
      className="sr-only"
      onChange={e => handleFiles(e.target.files)}
      disabled={uploading}
    />
  )
  if (images.length === 0 && !uploading) {
    return (
      <>
        <label className={`${addClassName} has-focus-visible:outline-2 has-focus-visible:outline-accent-DEFAULT`}>
          {t('gearPages.images.addPhotoShort')}
          {fileInput}
        </label>
        {errors}
      </>
    )
  }

  return (
    <div className="mt-2">
      <div className="flex items-center gap-2 flex-wrap">
        {images.map((doc, idx) => (
          <div
            key={doc.id}
            className="relative group w-16 h-16 rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700"
          >
            <PhotoButton
              image={doc}
              imageClassName="w-full h-full object-cover transition-transform group-hover:scale-105"
              onClick={() => setLightboxIdx(idx)}
            />
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center opacity-0 group-hover:opacity-100 transition-opacity bg-black/30">
              <svg className="w-5 h-5 text-white" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                <path
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  d="M21 21l-4.35-4.35M11 19a8 8 0 100-16 8 8 0 000 16z"
                />
                <path strokeLinecap="round" strokeLinejoin="round" d="M11 8v6M8 11h6" />
              </svg>
            </div>
            <DeletePhotoButton image={doc} className="top-0.5 right-0.5 w-5 h-5" onClick={() => handleDelete(doc.id)} />
          </div>
        ))}
        <label className="w-16 h-16 rounded-lg border-2 border-dashed border-neutral-200 dark:border-neutral-700 flex items-center justify-center cursor-pointer hover:border-accent-400 transition-colors text-neutral-400 hover:text-accent-DEFAULT has-focus-visible:outline-2 has-focus-visible:outline-accent-DEFAULT">
          {uploading ? <Spinner /> : <span className="text-lg">+</span>}
          {fileInput}
        </label>
      </div>
      {errors}

      {lightbox}
    </div>
  )
}

export function GearImagesSection({ gearId }: { gearId: string }) {
  const { t } = useTranslation()
  const { images, uploading, errors, handleFiles, handleDelete, setLightboxIdx, lightbox } = useGearImages(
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
    <section className={gearCard}>
      <div className={gearCardHeader}>
        <h2 className={gearCardTitle}>{t('gearPages.images.title')}</h2>
        <label className="-me-2 rounded-lg px-2 py-1 text-sm font-medium text-accent-DEFAULT hover:bg-accent-DEFAULT/10 has-focus-visible:outline-2 has-focus-visible:outline-accent-DEFAULT transition-colors cursor-pointer">
          {t('gearPages.images.addPhoto')}
          <input
            type="file"
            accept="image/*"
            className="sr-only"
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
        className={`@container m-4 rounded-lg border border-dashed p-3 transition-colors ${
          dragOver ? 'border-accent-400 bg-accent-DEFAULT/10' : 'border-neutral-300 dark:border-neutral-700'
        }`}
      >
        {uploading && (
          <div className="flex items-center justify-center py-4 text-sm text-neutral-400">
            <Spinner className="h-5 w-5 mr-2 text-accent-DEFAULT" />
            {t('gearPages.images.uploading')}
          </div>
        )}

        {images.length > 0 ? (
          <div className="grid grid-cols-2 gap-3 @xl:grid-cols-3 @4xl:grid-cols-4">
            {images.map((doc, idx) => (
              <div key={doc.id} className="relative group aspect-square rounded-lg overflow-hidden">
                <PhotoButton
                  image={doc}
                  imageClassName="w-full h-full object-cover"
                  onClick={() => setLightboxIdx(idx)}
                />
                <DeletePhotoButton image={doc} className="top-1 right-1 w-6 h-6" onClick={() => handleDelete(doc.id)} />
              </div>
            ))}
          </div>
        ) : !uploading ? (
          <div className="text-center py-8 text-sm text-neutral-400">{t('gearPages.images.empty')}</div>
        ) : null}
      </div>

      <div className="px-4 pb-4 empty:hidden">{errors}</div>

      {lightbox}
    </section>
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
  const { t } = useTranslation()
  const doc = images[currentIndex]
  const dialog = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const opener = document.activeElement
    dialog.current?.querySelector('button')?.focus()
    return () => {
      if (opener instanceof HTMLElement) opener.focus()
    }
  }, [])
  // The button for the next photo goes away at the last one; the keys keep working then.
  useEffect(() => {
    if (!dialog.current?.contains(document.activeElement)) dialog.current?.focus()
  }, [currentIndex])

  function handleKey(e: React.KeyboardEvent<HTMLDivElement>) {
    // The photo can be open above another dialog, which must not close with it.
    e.stopPropagation()
    if (e.key === 'Escape') onClose()
    if (e.key === 'ArrowLeft' && currentIndex > 0) onChange(currentIndex - 1)
    if (e.key === 'ArrowRight' && currentIndex < images.length - 1) onChange(currentIndex + 1)
    if (e.key !== 'Tab') return
    e.preventDefault()
    const buttons = [...e.currentTarget.querySelectorAll('button')]
    const current = buttons.findIndex(button => button === document.activeElement)
    const next = current < 0 ? (e.shiftKey ? -1 : 0) : (current + (e.shiftKey ? -1 : 1)) % buttons.length
    buttons.at(next)?.focus()
  }

  return (
    <div
      ref={dialog}
      role="dialog"
      aria-modal="true"
      aria-label={doc.title ?? doc.original_filename}
      tabIndex={-1}
      onKeyDown={handleKey}
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/80 focus:outline-none"
      onClick={onClose}
    >
      <button
        type="button"
        aria-label={t('common.close')}
        onClick={onClose}
        className="absolute top-4 right-4 w-10 h-10 rounded-full bg-white/10 text-white text-xl flex items-center justify-center hover:bg-white/20 transition-colors cursor-pointer z-10"
      >
        X
      </button>

      {currentIndex > 0 && (
        <button
          type="button"
          aria-label={t('photoGallery.previousPhoto')}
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
          type="button"
          aria-label={t('photoGallery.nextPhoto')}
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
function AuthenticatedGearImage({
  docId,
  size,
  className,
  alt,
}: {
  docId: string
  size?: GearImageSize
  className?: string
  alt?: string
}) {
  const { t } = useTranslation()
  const [blobUrl, setBlobUrl] = useState<string | null>(null)
  const [error, setError] = useState(false)

  useEffect(() => {
    let url: string | null = null
    let disposed = false
    downloadGearDocumentBlob(docId, size)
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
  }, [docId, size])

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
