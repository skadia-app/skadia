import { useQuery } from '@tanstack/react-query'
import { Upload } from 'lucide-react'
import { useLayoutEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { fetchGearDocuments, listComponentDocuments, uploadComponentDocument, uploadGearDocument } from '@/api/gear'
import type { GearDocument } from '@/api/types'
import { useWorkshopScope, type WorkshopRef, type CostReceipt } from '@/api/workshop'
import { useDocumentDownload, useDocumentRefresh } from '@/components/gear/useDocuments'
import { checkedDocument, uploadFailure } from '@/lib/documentUpload'
import { fieldClass, inputClass, linkClass, mutedClass, secondaryClass } from '../controls'
import { LoadFailed } from '../readState'

/** Ids of the receipts whose file no longer exists. */
export function deletedReceipts(receipts?: readonly Pick<CostReceipt, 'id' | 'deleted'>[] | null): ReadonlySet<string> {
  return new Set((receipts ?? []).filter(receipt => receipt.deleted).map(receipt => receipt.id))
}

export function ReceiptLinks({
  ids,
  documents,
  receipts,
}: {
  ids?: readonly string[]
  documents?: readonly GearDocument[]
  /** What the server knows about the receipts: their names, and whose file was deleted (named as such, nothing to download). */
  receipts?: readonly Pick<CostReceipt, 'id' | 'title' | 'deleted'>[] | null
}) {
  const { t } = useTranslation()
  const deleted = deletedReceipts(receipts)
  const { pending, failed, download } = useDocumentDownload()
  if (!ids?.length) return null
  return (
    <div className="space-y-1">
      <ul className="flex flex-wrap gap-x-3 gap-y-1">
        {ids.map(id => (
          <li key={id} className="min-w-0">
            {deleted.has(id) ? (
              <span className={mutedClass}>{t('workshop.costs.receipts.deleted')}</span>
            ) : (
              <button
                type="button"
                className={`${linkClass} text-start [overflow-wrap:anywhere] disabled:opacity-50`}
                disabled={pending !== undefined}
                onClick={() => void download(id, documents?.find(item => item.id === id)?.original_filename)}
              >
                {pending === id ? t('workshop.costs.receipts.downloading') : receiptName(id, documents, t, receipts)}
              </button>
            )}
          </li>
        ))}
      </ul>
      {failed && (
        <p className="text-sm text-rose-700 dark:text-rose-300" role="alert">
          {t('workshop.costs.receipts.downloadFailed')}
        </p>
      )}
    </div>
  )
}

function receiptName(
  id: string,
  documents: readonly GearDocument[] | undefined,
  t: ReturnType<typeof useTranslation>['t'],
  receipts?: readonly Pick<CostReceipt, 'id' | 'title'>[] | null,
) {
  const document = documents?.find(item => item.id === id)
  return (
    document?.title ||
    document?.original_filename ||
    receipts?.find(item => item.id === id)?.title ||
    t('workshop.costs.receipts.unnamed')
  )
}

interface ReceiptPickerProps {
  target?: WorkshopRef
  receipts?: readonly CostReceipt[] | null
  documents?: readonly GearDocument[]
  selected: readonly string[]
  onChange: (selected: string[]) => void
  onPending?: (pending: boolean) => void
  single?: boolean
  blocked?: ReadonlySet<string>
  locked?: ReadonlySet<string>
  allowUpload?: boolean
}

export function ReceiptPicker({
  target,
  receipts,
  documents,
  selected,
  onChange,
  onPending,
  single,
  blocked,
  locked,
  allowUpload,
}: ReceiptPickerProps) {
  const { t, i18n } = useTranslation()
  const scope = useWorkshopScope()
  const parentId = target?.id
  const kind = target?.kind
  const canUpload = !!parentId && (kind === 'gear' || kind === 'part') && scope.signedIn && allowUpload !== false
  const refresh = useDocumentRefresh()
  const scoped = useQuery({
    queryKey: [...scope.key, 'receipts', kind, parentId],
    queryFn: () => {
      if (!parentId) return []
      return scope.run(() => (kind === 'gear' ? fetchGearDocuments(parentId) : listComponentDocuments(parentId)))
    },
    enabled: canUpload,
    retry: false,
  })
  const [added, setAdded] = useState<GearDocument[]>([])
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  const uploading = useRef(false)
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  const byId = new Map(
    [...(documents ?? []), ...(scoped.data ?? []), ...added].map(document => [document.id, document]),
  )
  const names = [...byId.values()]
  const deleted = deletedReceipts(receipts)
  const label = (receiptId: string) =>
    deleted.has(receiptId) ? t('workshop.costs.receipts.deleted') : receiptName(receiptId, names, t, receipts)
  const ids = [...new Set([...(receipts?.map(receipt => receipt.id) ?? []), ...byId.keys(), ...selected])].sort(
    (a, b) => label(a).localeCompare(label(b), i18n.language, { numeric: true }),
  )

  async function upload(file?: File) {
    if (!file || !canUpload || !parentId || uploading.current) return
    uploading.current = true
    setPending(true)
    onPending?.(true)
    setError(undefined)
    try {
      const result =
        kind === 'gear'
          ? await uploadGearDocument(parentId, checkedDocument(file), { doc_type: 'receipt' })
          : await uploadComponentDocument(parentId, checkedDocument(file))
      await refresh()
      if (mounted.current && scope.active()) {
        setAdded(current => [...current, result])
        onChange(single ? [result.id] : [...new Set([...selected, result.id])])
      }
    } catch (failure) {
      if (mounted.current && scope.active()) setError(failure)
    } finally {
      uploading.current = false
      if (mounted.current && scope.active()) {
        setPending(false)
        onPending?.(false)
      }
    }
  }

  return (
    <div className="space-y-2">
      {single ? (
        <label className={fieldClass}>
          {t('workshop.costs.receipts.choose')}
          <select
            className={inputClass}
            value={selected[0] ?? ''}
            disabled={pending}
            onChange={event => onChange(event.target.value ? [event.target.value] : [])}
          >
            <option value="">{t('workshop.costs.receipts.noneSelected')}</option>
            {ids.map(id => (
              <option key={id} value={id} disabled={blocked?.has(id) || (deleted.has(id) && !selected.includes(id))}>
                {label(id)}
              </option>
            ))}
          </select>
        </label>
      ) : (
        <fieldset className="space-y-1" disabled={pending}>
          <legend className="text-sm font-medium">{t('workshop.costs.receipts.title')}</legend>
          {ids.length ? (
            <ul className="max-h-40 space-y-1 overflow-y-auto pe-1">
              {ids.map(id => (
                <li key={id}>
                  <label className="flex items-start gap-2 text-sm [overflow-wrap:anywhere]">
                    <input
                      type="checkbox"
                      className="mt-1 accent-accent-DEFAULT"
                      checked={selected.includes(id)}
                      disabled={locked?.has(id) || (!selected.includes(id) && (blocked?.has(id) || deleted.has(id)))}
                      onChange={event =>
                        onChange(event.target.checked ? [...selected, id] : selected.filter(item => item !== id))
                      }
                    />
                    {label(id)}
                  </label>
                </li>
              ))}
            </ul>
          ) : (
            <p className={mutedClass}>{t('workshop.costs.receipts.empty')}</p>
          )}
        </fieldset>
      )}
      {canUpload && (
        <div className="space-y-1">
          {/* The browser words its own file field in its language, not the app's. */}
          <label
            className={`${secondaryClass} has-disabled:cursor-not-allowed has-disabled:opacity-50 has-focus-visible:outline-2 has-focus-visible:outline-accent-DEFAULT`}
          >
            <Upload className="size-4" aria-hidden="true" />
            {t('workshop.costs.receipts.upload')}
            <input
              type="file"
              className="sr-only"
              accept="application/pdf,image/*"
              disabled={pending}
              onChange={event => {
                const file = event.target.files?.[0]
                event.target.value = ''
                void upload(file)
              }}
            />
          </label>
          <p className={mutedClass}>{t('workshop.costs.receipts.savedSeparately')}</p>
        </div>
      )}
      {pending && (
        <p className={mutedClass} role="status">
          {t('workshop.costs.receipts.uploading')}
        </p>
      )}
      {error !== undefined && (
        <p className="text-sm text-rose-700 dark:text-rose-300" role="alert">
          {uploadFailure(error, t, t('workshop.costs.receipts.uploadFailed'))}
        </p>
      )}
      {scoped.isError && <LoadFailed text={t('workshop.costs.receipts.loadFailed')} onRetry={scoped.refetch} />}
    </div>
  )
}
