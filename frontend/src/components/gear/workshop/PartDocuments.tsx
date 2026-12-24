import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Download, Trash2, Upload } from 'lucide-react'
import { deleteGearDocument, uploadComponentDocument } from '@/api/gear'
import type { GearDocument } from '@/api/types'
import { ComponentImagesSection } from '@/components/gear/detail/GearImages'
import { Spinner } from '@/components/ui/Spinner'
import { checkedDocument, uploadFailure } from '@/lib/documentUpload'
import { useModal } from '@/lib/modal'
import { secondaryClass } from './controls'
import { ReadState } from './readState'
import { useComponentDocuments, useDocumentDownload, useDocumentRefresh } from '../useDocuments'

export function PartDocuments({ partId, readOnly }: { partId: string; readOnly: boolean }) {
  const { t } = useTranslation()
  const refresh = useDocumentRefresh()
  const query = useComponentDocuments(partId)
  const downloads = useDocumentDownload()
  const upload = useMutation({
    mutationFn: async (file: File) => uploadComponentDocument(partId, checkedDocument(file)),
    onSuccess: refresh,
  })
  const { openModal } = useModal()
  const remove = useMutation({
    mutationFn: deleteGearDocument,
    onSuccess: refresh,
  })
  const rows = query.data?.filter(document => readOnly || !document.content_type.startsWith('image/')) ?? []

  function confirmDelete(document: GearDocument) {
    openModal({
      title: t('gearPages.documents.deleteTitle'),
      message: `${t('gearPages.documents.deleteMessage')} ${t('gearPages.documents.deleteKeepsBookings')}`,
      buttons: [
        { label: t('gearPages.actions.cancel'), variant: 'default', onClick: () => {} },
        { label: t('gearPages.actions.delete'), variant: 'destructive', onClick: () => remove.mutate(document.id) },
      ],
    })
  }

  return (
    <div className="space-y-3">
      {!readOnly && (
        <div>
          <ComponentImagesSection componentId={partId} addClassName={secondaryClass} />
        </div>
      )}
      <ReadState pending={query.isLoading} failed={query.isError} onRetry={query.refetch} />
      {readOnly && query.isSuccess && !rows.length && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshop.parts.noDocuments')}</p>
      )}
      {rows.length > 0 && (
        <ul className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
          {rows.map(document => (
            <li key={document.id} className="flex min-w-0 items-center justify-between gap-2 py-2 text-sm">
              <span className="wrap-anywhere">{document.title || document.original_filename}</span>
              <span className="flex shrink-0 gap-1">
                <button
                  type="button"
                  aria-label={t('workshop.parts.downloadDocument', {
                    name: document.title || document.original_filename,
                  })}
                  className={secondaryClass}
                  disabled={!!downloads.pending}
                  onClick={() => void downloads.download(document.id, document.original_filename)}
                >
                  {downloads.pending === document.id ? <Spinner /> : <Download className="size-4" aria-hidden="true" />}
                </button>
                {!readOnly && (
                  <button
                    type="button"
                    aria-label={t('workshop.parts.deleteDocument', {
                      name: document.title || document.original_filename,
                    })}
                    className={secondaryClass}
                    disabled={remove.isPending}
                    onClick={() => confirmDelete(document)}
                  >
                    <Trash2 className="size-4" aria-hidden="true" />
                  </button>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
      {downloads.failed && (
        <p role="alert" className="text-sm text-rose-700 dark:text-rose-300">
          {t('workshop.parts.downloadFailed')}
        </p>
      )}
      {remove.isError && (
        <p role="alert" className="text-sm text-rose-700 dark:text-rose-300">
          {t('workshop.parts.deleteDocumentFailed')}
        </p>
      )}
      {!readOnly && (
        <label className={`${secondaryClass} has-focus-visible:outline-2 has-focus-visible:outline-accent-DEFAULT`}>
          {upload.isPending ? <Spinner /> : <Upload className="size-4" aria-hidden="true" />}
          {t('workshop.parts.attachDocument')}
          <input
            type="file"
            className="sr-only"
            disabled={upload.isPending}
            onChange={event => {
              const file = event.target.files?.[0]
              if (file) upload.mutate(file)
              event.target.value = ''
            }}
          />
        </label>
      )}
      {upload.isError && (
        <p role="alert" className="text-sm text-rose-700 dark:text-rose-300">
          {uploadFailure(upload.error, t, t('workshop.parts.uploadFailed'))}
        </p>
      )}
    </div>
  )
}
