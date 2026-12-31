import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  fetchPendingReviewGear,
  confirmGear,
  rejectGear,
  updateAndConfirmGear,
  type PendingReviewGear,
} from '@/api/documents'
import { downloadGearDocumentFile } from '@/api/gear'
import { formatMoney } from '@/lib/currency'
import { weightText } from '@/lib/technicalUnits'
import { useUser } from '@/providers/UserProvider'
import { invalidateAfterGearChange } from '@/lib/gearInvalidation'
import { useToast } from '@/lib/toast'
import { triggerBlobDownload } from '@/lib/utils'

const GEAR_TYPES = ['bike', 'shoes', 'goggles', 'ski', 'paddle', 'other'] as const

// Only these types may be shown by the browser inside a tab of this origin;
// anything else is saved as a file instead.
const INLINE_VIEWABLE_TYPE = /^(application\/pdf|image\/(jpeg|png|webp|gif|bmp))$/

const FALLBACK_EXTENSION: Record<string, string> = {
  'application/pdf': '.pdf',
  'image/jpeg': '.jpg',
  'image/png': '.png',
  'image/webp': '.webp',
  'image/gif': '.gif',
  'image/bmp': '.bmp',
  'image/tiff': '.tiff',
}

function fallbackFilename(type: string): string {
  return `document${FALLBACK_EXTENSION[type] ?? ''}`
}

export default function DocumentReviewPage() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const qc = useQueryClient()
  const { data: items = [], isLoading } = useQuery({
    queryKey: ['pending-review-gear'],
    queryFn: fetchPendingReviewGear,
    refetchInterval: 10_000,
    refetchIntervalInBackground: false,
  })

  const confirmMutation = useMutation({
    mutationFn: confirmGear,
    onSuccess: () => qc.invalidateQueries({ queryKey: ['pending-review-gear'] }),
  })

  const rejectMutation = useMutation({
    mutationFn: rejectGear,
    onSuccess: () => qc.invalidateQueries({ queryKey: ['pending-review-gear'] }),
  })

  const updateConfirmMutation = useMutation({
    mutationFn: ({ id, data }: { id: string; data: Record<string, unknown> }) => updateAndConfirmGear(id, data),
    onSuccess: () => invalidateAfterGearChange(qc),
  })

  // One object URL per document shown in a tab, kept until the page closes so
  // a tab can be reloaded or saved meanwhile. Saved files use their own
  // short-lived URL.
  const tabUrls = useRef(new Map<string, string>())
  useEffect(() => {
    const urls = tabUrls.current
    return () => {
      for (const url of urls.values()) URL.revokeObjectURL(url)
      urls.clear()
    }
  }, [])

  // The tab is opened synchronously in the click so the popup blocker allows
  // it; the authenticated download fills it afterwards.
  const openSourceDocument = useCallback(
    async (docId: string) => {
      const tab = window.open('', '_blank')
      if (tab) tab.opener = null
      try {
        const cachedUrl = tabUrls.current.get(docId)
        if (tab && cachedUrl) {
          tab.location.href = cachedUrl
          return
        }
        const { blob, filename } = await downloadGearDocumentFile(docId)
        if (tab && INLINE_VIEWABLE_TYPE.test(blob.type)) {
          const url = URL.createObjectURL(blob)
          tabUrls.current.set(docId, url)
          tab.location.href = url
          return
        }
        tab?.close()
        triggerBlobDownload(blob, filename ?? fallbackFilename(blob.type))
      } catch {
        tab?.close()
        addToast({ type: 'error', title: t('documentReview.sourceDocumentFailed'), duration: 0 })
      }
    },
    [addToast, t],
  )

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('documentReview.loading')}</div>
  }

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('documentReview.title')}</h1>
        <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('documentReview.description')}</p>
      </div>

      {items.length === 0 ? (
        <div className="text-center py-16 text-neutral-400">
          <p className="text-lg">{t('documentReview.emptyTitle')}</p>
          <p className="text-sm mt-1">{t('documentReview.emptyDescription')}</p>
        </div>
      ) : (
        <div className="space-y-3">
          {items.map(item => (
            <PendingGearCard
              key={item.id}
              item={item}
              onConfirm={() => confirmMutation.mutate(item.id)}
              onReject={() => rejectMutation.mutate(item.id)}
              onUpdateConfirm={data => updateConfirmMutation.mutate({ id: item.id, data })}
              onOpenSourceDocument={openSourceDocument}
              isConfirming={confirmMutation.isPending || updateConfirmMutation.isPending}
              isRejecting={rejectMutation.isPending}
            />
          ))}
        </div>
      )}
    </div>
  )
}

function PendingGearCard({
  item,
  onConfirm,
  onReject,
  onUpdateConfirm,
  onOpenSourceDocument,
  isConfirming,
  isRejecting,
}: {
  item: PendingReviewGear
  onConfirm: () => void
  onReject: () => void
  onUpdateConfirm: (data: Record<string, unknown>) => void
  onOpenSourceDocument: (docId: string) => void
  isConfirming: boolean
  isRejecting: boolean
}) {
  const { t, i18n } = useTranslation()
  const { units } = useUser()
  const [editing, setEditing] = useState(false)
  const [editData, setEditData] = useState({
    name: item.name,
    type: item.type,
    brand: item.brand ?? '',
    model: item.model ?? '',
  })

  function handleSaveAndConfirm() {
    onUpdateConfirm({
      name: editData.name,
      type: editData.type,
      brand: editData.brand || null,
      model: editData.model || null,
    })
  }

  return (
    <div className="border border-amber-200 dark:border-amber-800/50 rounded-xl p-4 bg-amber-50/50 dark:bg-amber-900/10">
      <div className="flex items-start justify-between gap-4">
        <div className="flex-1 space-y-1 min-w-0">
          <div className="flex items-center gap-2">
            <span
              className="inline-flex items-center px-2 py-0.5 rounded text-xs font-medium
                             bg-amber-100 text-amber-800 dark:bg-amber-800/30 dark:text-amber-300"
            >
              {t('documentReview.aiSuggestion')}
            </span>
            {!editing && <span className="text-sm text-neutral-500 dark:text-neutral-400">{item.type}</span>}
          </div>

          {editing ? (
            <div className="grid grid-cols-2 gap-2 mt-2">
              <div className="col-span-2">
                <label className="text-xs text-neutral-500 dark:text-neutral-400 mb-0.5 block">
                  {t('documentReview.fields.name')}
                </label>
                <input
                  type="text"
                  value={editData.name}
                  onChange={e => setEditData(d => ({ ...d, name: e.target.value }))}
                  className="w-full px-2 py-1 text-sm rounded border border-neutral-300 dark:border-neutral-600
                             bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100
                             focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                />
              </div>
              <div>
                <label className="text-xs text-neutral-500 dark:text-neutral-400 mb-0.5 block">
                  {t('documentReview.fields.type')}
                </label>
                <select
                  value={editData.type}
                  onChange={e => setEditData(d => ({ ...d, type: e.target.value }))}
                  className="w-full px-2 py-1 text-sm rounded border border-neutral-300 dark:border-neutral-600
                             bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100
                             focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                >
                  {GEAR_TYPES.map(type => (
                    <option key={type} value={type}>
                      {t(`documentReview.gearTypes.${type}`)}
                    </option>
                  ))}
                </select>
              </div>
              <div>
                <label className="text-xs text-neutral-500 dark:text-neutral-400 mb-0.5 block">
                  {t('documentReview.fields.brand')}
                </label>
                <input
                  type="text"
                  value={editData.brand}
                  onChange={e => setEditData(d => ({ ...d, brand: e.target.value }))}
                  className="w-full px-2 py-1 text-sm rounded border border-neutral-300 dark:border-neutral-600
                             bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100
                             focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                />
              </div>
              <div className="col-span-2">
                <label className="text-xs text-neutral-500 dark:text-neutral-400 mb-0.5 block">
                  {t('documentReview.fields.model')}
                </label>
                <input
                  type="text"
                  value={editData.model}
                  onChange={e => setEditData(d => ({ ...d, model: e.target.value }))}
                  className="w-full px-2 py-1 text-sm rounded border border-neutral-300 dark:border-neutral-600
                             bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100
                             focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                />
              </div>
            </div>
          ) : (
            <>
              <p className="font-medium text-neutral-900 dark:text-neutral-100">{item.name}</p>
              {item.brand && <p className="text-sm text-neutral-500 dark:text-neutral-400">{item.brand}</p>}
              {(item.model || item.purchase_price != null || item.weight_g != null || item.notes) && (
                <div className="grid grid-cols-2 gap-x-4 gap-y-1 text-sm mt-2">
                  {item.model && (
                    <>
                      <span className="text-neutral-500 dark:text-neutral-400">{t('documentReview.fields.model')}</span>
                      <span className="text-neutral-800 dark:text-neutral-200">{item.model}</span>
                    </>
                  )}
                  {item.purchase_price != null && (
                    <>
                      <span className="text-neutral-500 dark:text-neutral-400">{t('documentReview.fields.price')}</span>
                      <span className="text-neutral-800 dark:text-neutral-200">
                        {formatMoney(item.purchase_price, item.currency, i18n.language)}
                      </span>
                    </>
                  )}
                  {item.weight_g != null && (
                    <>
                      <span className="text-neutral-500 dark:text-neutral-400">
                        {t('documentReview.fields.weight')}
                      </span>
                      <span className="text-neutral-800 dark:text-neutral-200">
                        {weightText(item.weight_g, units, i18n.language)}
                      </span>
                    </>
                  )}
                  {item.notes && (
                    <>
                      <span className="text-neutral-500 dark:text-neutral-400">{t('documentReview.fields.notes')}</span>
                      <span className="text-neutral-800 dark:text-neutral-200 truncate">{item.notes}</span>
                    </>
                  )}
                </div>
              )}
            </>
          )}

          {item.source_document_id && (
            <button
              type="button"
              onClick={() => onOpenSourceDocument(item.source_document_id as string)}
              className="inline-block text-xs mt-1 hover:underline cursor-pointer"
              style={{ color: 'var(--color-accent-600)' }}
            >
              {t('documentReview.showSourceDocument')}
            </button>
          )}
        </div>

        <div className="flex flex-col gap-2 flex-shrink-0 items-end">
          <div className="flex gap-2">
            <button
              onClick={onReject}
              disabled={isRejecting}
              className="px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                         text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800
                         disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
            >
              {t('documentReview.reject')}
            </button>
            {editing ? (
              <>
                <button
                  onClick={() => setEditing(false)}
                  className="px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                             text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800
                             cursor-pointer transition-colors"
                >
                  {t('common.cancel')}
                </button>
                <button
                  onClick={handleSaveAndConfirm}
                  disabled={isConfirming}
                  className="px-3 py-1.5 text-sm rounded-lg text-white
                             hover:opacity-90 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                  style={{ backgroundColor: 'var(--color-accent-DEFAULT)' }}
                >
                  {t('documentReview.saveAndConfirm')}
                </button>
              </>
            ) : (
              <>
                <button
                  onClick={() => setEditing(true)}
                  className="px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                             text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800
                             cursor-pointer transition-colors"
                >
                  {t('documentReview.edit')}
                </button>
                <button
                  onClick={onConfirm}
                  disabled={isConfirming}
                  className="px-3 py-1.5 text-sm rounded-lg text-white
                             hover:opacity-90 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                  style={{ backgroundColor: 'var(--color-accent-DEFAULT)' }}
                >
                  {t('documentReview.confirm')}
                </button>
              </>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}
