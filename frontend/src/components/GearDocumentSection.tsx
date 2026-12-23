import { useState, useRef, useCallback, useEffect, useId } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { refusalDetail } from '@/api/client'
import { uploadGearDocument, deleteGearDocument, downloadGearDocument } from '@/api/gear'
import { useToast } from '@/lib/toast'
import type { GearDocument } from '@/api/types'
import ConfirmModal from '@/components/ConfirmModal'
import { CurrencyInput } from '@/components/ui/CurrencyInput'
import { ModalShell } from '@/components/ui/ModalShell'
import { useAccountCurrency } from '@/providers/UserProvider'
import { linkClass } from '@/components/gear/workshop/controls'
import { formatMoney, parseCurrency } from '@/lib/currency'
import DocumentPreviewPanel from '@/components/DocumentPreviewPanel'
import { fmtBytes } from '@/lib/format'
import { MAX_DOCUMENT_BYTES } from '@/lib/documentUpload'
import { useDocumentRefresh, useGearDocuments } from '@/components/gear/useDocuments'

const COMPACT_INPUT_CLASS =
  'w-full px-4 py-2 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 placeholder:text-neutral-400 text-sm focus:outline-none focus:ring-1 focus:ring-accent-400'

interface Props {
  gearId: string
  /** Opens the cost page where amounts are booked; without one they are recorded with the document. */
  onShowCosts?: () => void
}

function docTypeLabel(docType: string, t: ReturnType<typeof useTranslation>['t']): string {
  const labels: Record<string, string> = {
    receipt: t('gearPages.documents.types.receipt'),
    invoice: t('gearPages.documents.types.invoice'),
    warranty: t('gearPages.documents.types.warranty'),
    manual: t('gearPages.documents.types.manual'),
    photo: t('gearPages.documents.types.photo'),
    other: t('gearPages.documents.types.other'),
  }
  return labels[docType] ?? t('gearPages.documents.types.unknown')
}

function DocTypeIcon({ docType, className = 'w-5 h-5' }: { docType: string; className?: string }) {
  switch (docType) {
    case 'receipt':
    case 'invoice':
      return (
        <svg className={className} fill="none" viewBox="0 0 24 24" strokeWidth={1.5} stroke="currentColor">
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M19.5 14.25v-2.625a3.375 3.375 0 0 0-3.375-3.375h-1.5A1.125 1.125 0 0 1 13.5 7.125v-1.5a3.375 3.375 0 0 0-3.375-3.375H8.25m0 12.75h7.5m-7.5 3H12M10.5 2.25H5.625c-.621 0-1.125.504-1.125 1.125v17.25c0 .621.504 1.125 1.125 1.125h12.75c.621 0 1.125-.504 1.125-1.125V11.25a9 9 0 0 0-9-9Z"
          />
        </svg>
      )
    case 'warranty':
      return (
        <svg className={className} fill="none" viewBox="0 0 24 24" strokeWidth={1.5} stroke="currentColor">
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M9 12.75 11.25 15 15 9.75m-3-7.036A11.959 11.959 0 0 1 3.598 6 11.99 11.99 0 0 0 3 9.749c0 5.592 3.824 10.29 9 11.623 5.176-1.332 9-6.03 9-11.622 0-1.31-.21-2.571-.598-3.751h-.152c-3.196 0-6.1-1.248-8.25-3.285Z"
          />
        </svg>
      )
    case 'manual':
      return (
        <svg className={className} fill="none" viewBox="0 0 24 24" strokeWidth={1.5} stroke="currentColor">
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M12 6.042A8.967 8.967 0 0 0 6 3.75c-1.052 0-2.062.18-3 .512v14.25A8.987 8.987 0 0 1 6 18c2.305 0 4.408.867 6 2.292m0-14.25a8.966 8.966 0 0 1 6-2.292c1.052 0 2.062.18 3 .512v14.25A8.987 8.987 0 0 0 18 18a8.967 8.967 0 0 0-6 2.292m0-14.25v14.25"
          />
        </svg>
      )
    case 'photo':
      return (
        <svg className={className} fill="none" viewBox="0 0 24 24" strokeWidth={1.5} stroke="currentColor">
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="m2.25 15.75 5.159-5.159a2.25 2.25 0 0 1 3.182 0l5.159 5.159m-1.5-1.5 1.409-1.409a2.25 2.25 0 0 1 3.182 0l2.909 2.909m-18 3.75h16.5a1.5 1.5 0 0 0 1.5-1.5V6a1.5 1.5 0 0 0-1.5-1.5H3.75A1.5 1.5 0 0 0 2.25 6v12a1.5 1.5 0 0 0 1.5 1.5Zm10.5-11.25h.008v.008h-.008V8.25Zm.375 0a.375.375 0 1 1-.75 0 .375.375 0 0 1 .75 0Z"
          />
        </svg>
      )
    default:
      return (
        <svg className={className} fill="none" viewBox="0 0 24 24" strokeWidth={1.5} stroke="currentColor">
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M18.375 12.739l-7.693 7.693a4.5 4.5 0 0 1-6.364-6.364l10.94-10.94A3 3 0 1 1 19.5 7.372L8.552 18.32m.009-.01-.01.01m5.699-9.941-7.81 7.81a1.5 1.5 0 0 0 2.112 2.13"
          />
        </svg>
      )
  }
}

const STATUS_STYLES: Record<string, string> = {
  idle: 'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400',
  pending: 'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400',
  processed: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400',
  failed: 'bg-rose-100 text-rose-700 dark:bg-rose-900/30 dark:text-rose-400',
}

function processingStatusLabel(status: string, t: ReturnType<typeof useTranslation>['t']): string {
  const labels: Record<string, string> = {
    idle: t('gearPages.documents.status.idle'),
    pending: t('gearPages.documents.status.pending'),
    processed: t('gearPages.documents.status.processed'),
    failed: t('gearPages.documents.status.failed'),
  }
  return labels[status] ?? t('gearPages.documents.status.unknown')
}

function showProcessingBadge(status?: string): boolean {
  return !!status && !['idle', 'processed'].includes(status)
}

function formatDate(dateStr: string, locale: string): string {
  const d = new Date(dateStr)
  return d.toLocaleDateString(locale || undefined, { day: '2-digit', month: '2-digit', year: 'numeric' })
}

/** Documented amounts per currency; one sum over several currencies would be wrong. */
function documentTotals(documents: readonly GearDocument[]) {
  const totals = new Map<string, number>()
  for (const { document_amount: amount, document_currency: currency = '' } of documents) {
    if (amount) totals.set(currency, (totals.get(currency) ?? 0) + amount)
  }
  return [...totals].map(([currency, amount]) => ({ currency, amount }))
}

export default function GearDocumentSection({ gearId, onShowCosts }: Props) {
  const { t, i18n } = useTranslation()
  const refresh = useDocumentRefresh()
  const { addToast } = useToast()
  const [collapsed, setCollapsed] = useState<boolean | null>(null)
  const [uploadOpen, setUploadOpen] = useState(false)
  const [previewDoc, setPreviewDoc] = useState<GearDocument | null>(null)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)
  const [pendingDocIds, setPendingDocIds] = useState<Set<string>>(new Set())

  const { data: documents = [], isLoading } = useGearDocuments(gearId, {
    // Poll faster while we have pending documents awaiting processing
    refetchInterval: pendingDocIds.size > 0 ? 3000 : false,
  })

  // Check if any pending documents have finished processing
  useEffect(() => {
    if (pendingDocIds.size === 0) return
    const resolved = new Set<string>()
    for (const docId of pendingDocIds) {
      const doc = documents.find(d => d.id === docId)
      if (!doc) continue
      if (doc.processing_status === 'processed') {
        resolved.add(docId)
        addToast({
          type: 'success',
          title: t('gearPages.documents.toasts.processed'),
          message: doc.title || doc.original_filename,
        })
      } else if (doc.processing_status === 'failed') {
        resolved.add(docId)
        addToast({
          type: 'error',
          title: t('gearPages.documents.toasts.processingFailed'),
          message: doc.title || doc.original_filename,
          duration: 0,
        })
      }
    }
    if (resolved.size > 0) {
      setPendingDocIds(prev => {
        const next = new Set(prev)
        for (const id of resolved) next.delete(id)
        return next
      })
    }
  }, [documents, pendingDocIds, addToast])

  // Filter out pure images (they are shown in GearImagesSection)
  const docs = documents.filter(d => !d.content_type.startsWith('image/') || d.doc_type !== 'photo')

  const deleteMutation = useMutation({
    mutationFn: (docId: string) => deleteGearDocument(docId),
    onSuccess: () => {
      void refresh()
      setDeleteConfirmId(null)
      if (previewDoc && deleteConfirmId === previewDoc.id) setPreviewDoc(null)
    },
  })

  // Cost summary
  const totals = documentTotals(docs)

  const isCollapsed = collapsed ?? docs.length === 0

  if (isLoading) return null

  return (
    <>
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
        <button
          type="button"
          aria-expanded={!isCollapsed}
          onClick={() => setCollapsed(!isCollapsed)}
          className="w-full flex items-center justify-between px-4 py-3 text-sm font-medium text-neutral-900 dark:text-neutral-100 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-colors cursor-pointer"
        >
          <span>
            {t('gearPages.documents.title')}{' '}
            {docs.length > 0 && <span className="text-neutral-400">({docs.length})</span>}
          </span>
          <svg
            className={`w-4 h-4 text-neutral-400 transition-transform ${isCollapsed ? '-rotate-90' : ''}`}
            viewBox="0 0 20 20"
            fill="currentColor"
            aria-hidden="true"
          >
            <path
              fillRule="evenodd"
              d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
              clipRule="evenodd"
            />
          </svg>
        </button>

        {!isCollapsed && (
          <div className="border-t border-neutral-100 dark:border-neutral-800">
            {/* Cost summary */}
            {!onShowCosts && totals.length > 0 && (
              <div className="mx-4 mt-3 px-3 py-2 rounded-lg bg-neutral-50 dark:bg-neutral-800/50 flex items-center gap-2">
                <svg className="w-4 h-4 text-neutral-400" viewBox="0 0 20 20" fill="currentColor">
                  <path d="M10 18a8 8 0 100-16 8 8 0 000 16zM8.736 6.979C9.208 6.193 9.696 6 10 6c.304 0 .792.193 1.264.979a1 1 0 001.715-1.029C12.279 4.784 11.232 4 10 4s-2.279.784-2.979 1.95c-.285.475-.507 1-.67 1.55H6a1 1 0 000 2h.013a9.358 9.358 0 000 1H6a1 1 0 100 2h.351c.163.55.385 1.075.67 1.55C7.721 15.216 8.768 16 10 16s2.279-.784 2.979-1.95a1 1 0 10-1.715-1.029c-.472.786-.96.979-1.264.979-.304 0-.792-.193-1.264-.979a5.389 5.389 0 01-.421-.821H10a1 1 0 100-2H8.014a7.36 7.36 0 010-1H10a1 1 0 100-2H8.315c.134-.292.29-.566.421-.821z" />
                </svg>
                <span className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                  {t('gearPages.documents.documentedCosts', {
                    amount: totals.map(total => formatMoney(total.amount, total.currency, i18n.language)).join(' · '),
                  })}
                </span>
              </div>
            )}

            {/* Document list */}
            {docs.length > 0 ? (
              <div className="divide-y divide-neutral-100 dark:divide-neutral-800">
                {docs.map(doc => (
                  <button
                    key={doc.id}
                    onClick={() => setPreviewDoc(doc)}
                    className="w-full flex items-center gap-3 px-4 py-3 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-colors cursor-pointer text-left"
                  >
                    <span className="flex-shrink-0 text-neutral-400">
                      <DocTypeIcon docType={doc.doc_type} />
                    </span>
                    <div className="flex-1 min-w-0">
                      <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">
                        {doc.title || doc.original_filename}
                      </div>
                      <div className="flex items-center gap-2 mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                        <span>{docTypeLabel(doc.doc_type, t)}</span>
                        <span>·</span>
                        <span>{fmtBytes(doc.file_size_bytes)}</span>
                        {doc.document_date && (
                          <>
                            <span>·</span>
                            <span>{formatDate(doc.document_date, i18n.language)}</span>
                          </>
                        )}
                        {doc.document_amount != null && doc.document_amount > 0 && (
                          <>
                            <span>·</span>
                            <span className="font-medium text-neutral-700 dark:text-neutral-300">
                              {formatMoney(doc.document_amount, doc.document_currency, i18n.language)}
                            </span>
                          </>
                        )}
                      </div>
                    </div>
                    {showProcessingBadge(doc.processing_status) && (
                      <span
                        className={`text-[10px] px-1.5 py-0.5 rounded-full font-medium flex-shrink-0 ${STATUS_STYLES[doc.processing_status ?? 'pending'] ?? STATUS_STYLES.pending}`}
                      >
                        {processingStatusLabel(doc.processing_status ?? 'pending', t)}
                      </span>
                    )}
                  </button>
                ))}
              </div>
            ) : (
              <div className="px-4 py-6 text-center text-sm text-neutral-400">{t('gearPages.documents.empty')}</div>
            )}

            {/* Add button */}
            <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-3 border-t border-neutral-100 dark:border-neutral-800">
              <button
                onClick={() => setUploadOpen(true)}
                className="text-xs text-[var(--color-accent-DEFAULT,#F97316)] hover:text-[var(--color-accent-600,#EA580C)] cursor-pointer font-medium"
              >
                {t('gearPages.documents.add')}
              </button>
              {onShowCosts && (
                <button type="button" className={`${linkClass} text-xs`} onClick={onShowCosts}>
                  {t('gearPages.documents.bookUnderCosts')}
                </button>
              )}
            </div>
          </div>
        )}
      </div>

      {/* Upload Dialog */}
      {uploadOpen && (
        <UploadDialog
          gearId={gearId}
          withAmount={!onShowCosts}
          onClose={() => setUploadOpen(false)}
          onSuccess={newDoc => {
            void refresh()
            if (newDoc?.id && newDoc.processing_status === 'pending') {
              setPendingDocIds(prev => new Set(prev).add(newDoc.id))
            }
            setUploadOpen(false)
          }}
        />
      )}

      {/* Preview Panel */}
      {previewDoc && (
        <DocumentPreviewPanel
          key={previewDoc.id}
          documentId={previewDoc.id}
          contentType={previewDoc.content_type}
          filename={previewDoc.original_filename}
          title={previewDoc.title}
          details={[
            docTypeLabel(previewDoc.doc_type, t),
            fmtBytes(previewDoc.file_size_bytes),
            previewDoc.document_date && formatDate(previewDoc.document_date, i18n.language),
          ]
            .filter(Boolean)
            .join(' · ')}
          load={() => downloadGearDocument(previewDoc.id)}
          onClose={() => setPreviewDoc(null)}
          onDelete={() => setDeleteConfirmId(previewDoc.id)}
        />
      )}

      {/* Delete Confirm */}
      {deleteConfirmId && (
        <ConfirmModal
          title={t('gearPages.documents.deleteTitle')}
          message={[t('gearPages.documents.deleteMessage'), t('gearPages.documents.deleteKeepsBookings')]}
          confirmLabel={t('gearPages.actions.delete')}
          onConfirm={() => deleteMutation.mutate(deleteConfirmId)}
          onClose={() => setDeleteConfirmId(null)}
          isPending={deleteMutation.isPending}
        />
      )}
    </>
  )
}

// ── Upload Dialog ─────────────────────────────────────────────────────────────

function UploadDialog({
  gearId,
  withAmount,
  onClose,
  onSuccess,
}: {
  gearId: string
  withAmount: boolean
  onClose: () => void
  onSuccess: (doc: GearDocument) => void
}) {
  const { t } = useTranslation()
  const [file, setFile] = useState<File | null>(null)
  const [tooLarge, setTooLarge] = useState(false)
  const [docType, setDocType] = useState('receipt')
  const [title, setTitle] = useState('')
  const [docDate, setDocDate] = useState('')
  const [amount, setAmount] = useState('')
  const [currency, setCurrency] = useState(useAccountCurrency() ?? '')
  const currencyId = useId()
  const [dragOver, setDragOver] = useState(false)
  const fileInputRef = useRef<HTMLInputElement>(null)

  const uploadMutation = useMutation({
    mutationFn: () =>
      uploadGearDocument(gearId, file!, {
        doc_type: docType,
        title: title || undefined,
        document_date: docDate || undefined,
        document_amount: amount ? parseFloat(amount) : undefined,
        document_currency: amount ? currency : undefined,
      }),
    onSuccess: data => onSuccess(data),
  })

  function choose(chosen: File | undefined) {
    if (!chosen) return
    const fits = chosen.size <= MAX_DOCUMENT_BYTES
    setFile(fits ? chosen : null)
    setTooLarge(!fits)
  }

  const handleDrop = useCallback((e: React.DragEvent) => {
    e.preventDefault()
    setDragOver(false)
    choose(e.dataTransfer.files[0])
  }, [])

  const handleFileSelect = useCallback((e: React.ChangeEvent<HTMLInputElement>) => {
    choose(e.target.files?.[0])
    // Choosing the same file again counts as a new choice.
    e.target.value = ''
  }, [])

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-lg" className="p-0 overflow-hidden">
      <div className="flex items-center justify-between px-6 pt-5 pb-3">
        <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">{t('gearPages.documents.add')}</h3>
        <button
          onClick={onClose}
          className="w-8 h-8 rounded-full hover:bg-neutral-100 dark:hover:bg-neutral-800 flex items-center justify-center text-neutral-400 hover:text-neutral-600 cursor-pointer transition-colors"
        >
          <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
            <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
          </svg>
        </button>
      </div>

      <div className="px-6 pb-6 space-y-4">
        {/* Drop zone */}
        <div
          onDragOver={e => {
            e.preventDefault()
            setDragOver(true)
          }}
          onDragLeave={() => setDragOver(false)}
          onDrop={handleDrop}
          onClick={() => fileInputRef.current?.click()}
          className={`rounded-xl border-2 border-dashed p-6 text-center cursor-pointer transition-colors ${
            dragOver
              ? 'border-[var(--color-accent-DEFAULT,#F97316)] bg-[var(--color-accent-DEFAULT,#F97316)]/5'
              : file
                ? 'border-emerald-300 dark:border-emerald-700 bg-emerald-50 dark:bg-emerald-900/10'
                : 'border-neutral-200 dark:border-neutral-700 hover:border-neutral-300 dark:hover:border-neutral-600'
          }`}
        >
          <input
            ref={fileInputRef}
            type="file"
            accept=".pdf,.jpg,.jpeg,.png,.webp,application/pdf,image/jpeg,image/png,image/webp"
            className="hidden"
            onChange={handleFileSelect}
          />
          {file ? (
            <div className="space-y-1">
              <svg className="w-8 h-8 mx-auto text-emerald-500" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fillRule="evenodd"
                  d="M16.707 5.293a1 1 0 010 1.414l-8 8a1 1 0 01-1.414 0l-4-4a1 1 0 011.414-1.414L8 12.586l7.293-7.293a1 1 0 011.414 0z"
                  clipRule="evenodd"
                />
              </svg>
              <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{file.name}</p>
              <p className="text-xs text-neutral-400">{fmtBytes(file.size)}</p>
            </div>
          ) : (
            <div className="space-y-2">
              <svg
                className="w-10 h-10 mx-auto text-neutral-300 dark:text-neutral-600"
                viewBox="0 0 20 20"
                fill="currentColor"
              >
                <path
                  fillRule="evenodd"
                  d="M3 17a1 1 0 011-1h12a1 1 0 110 2H4a1 1 0 01-1-1zM6.293 6.707a1 1 0 010-1.414l3-3a1 1 0 011.414 0l3 3a1 1 0 01-1.414 1.414L11 5.414V13a1 1 0 11-2 0V5.414L7.707 6.707a1 1 0 01-1.414 0z"
                  clipRule="evenodd"
                />
              </svg>
              <p className="text-sm text-neutral-500 dark:text-neutral-400">
                {t('gearPages.documents.dropPrefix')}{' '}
                <span className="text-[var(--color-accent-DEFAULT,#F97316)] font-medium">
                  {t('gearPages.documents.chooseFile')}
                </span>
              </p>
              <p className="text-xs text-neutral-400">{t('gearPages.documents.fileHint')}</p>
            </div>
          )}
        </div>

        {tooLarge && (
          <p role="alert" className="text-sm text-rose-700 dark:text-rose-300">
            {t('gearPages.documents.fileTooLarge')}
          </p>
        )}

        {/* Form fields */}
        <div className="grid grid-cols-2 gap-3">
          <div className="col-span-2">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1 block">
              {t('gearPages.form.type')}
            </label>
            <select value={docType} onChange={e => setDocType(e.target.value)} className={COMPACT_INPUT_CLASS}>
              <option value="receipt">{t('gearPages.documents.types.receipt')}</option>
              <option value="warranty">{t('gearPages.documents.types.warranty')}</option>
              <option value="manual">{t('gearPages.documents.types.manual')}</option>
              <option value="photo">{t('gearPages.documents.types.photo')}</option>
              <option value="other">{t('gearPages.documents.types.other')}</option>
            </select>
          </div>

          <div className="col-span-2">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1 block">
              {t('gearPages.documents.titleOptional')}
            </label>
            <input
              type="text"
              value={title}
              onChange={e => setTitle(e.target.value)}
              placeholder={t('gearPages.documents.placeholders.title')}
              className={COMPACT_INPUT_CLASS}
            />
          </div>

          <div className={withAmount ? undefined : 'col-span-2'}>
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1 block">
              {t('gearPages.documents.dateOptional')}
            </label>
            <input
              type="date"
              value={docDate}
              onChange={e => setDocDate(e.target.value)}
              className={COMPACT_INPUT_CLASS}
            />
          </div>

          {withAmount ? (
            <>
              <div>
                <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1 block">
                  {t('gearPages.documents.amount')}
                </label>
                <input
                  type="number"
                  step="0.01"
                  min="0"
                  value={amount}
                  onChange={e => setAmount(e.target.value)}
                  placeholder={t('gearPages.documents.placeholders.amount')}
                  className={COMPACT_INPUT_CLASS}
                />
              </div>

              <div className="col-span-2">
                <label
                  htmlFor={currencyId}
                  className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1 block"
                >
                  {t('gearPages.documents.currency')}
                </label>
                <CurrencyInput id={currencyId} value={currency} onChange={setCurrency} required={!!amount} />
              </div>
            </>
          ) : (
            <p className="col-span-2 text-sm text-neutral-500 dark:text-neutral-400">
              {t('gearPages.documents.amountUnderCosts')}
            </p>
          )}
        </div>

        {/* Upload error */}
        {uploadMutation.isError && (
          <p className="text-sm text-rose-500">
            {t('gearPages.documents.uploadFailed', {
              message: refusalDetail(uploadMutation.error) ?? t('gearPages.common.unknown'),
            })}
          </p>
        )}

        {/* Actions */}
        <div className="flex justify-end gap-2 pt-2">
          <button
            onClick={onClose}
            className="px-4 py-2 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
          >
            {t('gearPages.actions.cancel')}
          </button>
          <button
            onClick={() => uploadMutation.mutate()}
            disabled={!file || (!!amount && !parseCurrency(currency)) || uploadMutation.isPending}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-[var(--color-accent-DEFAULT,#F97316)] hover:bg-[var(--color-accent-600,#EA580C)] disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {uploadMutation.isPending ? (
              <span className="flex items-center gap-2">
                <svg className="animate-spin h-4 w-4" viewBox="0 0 24 24">
                  <circle
                    className="opacity-25"
                    cx="12"
                    cy="12"
                    r="10"
                    stroke="currentColor"
                    strokeWidth="4"
                    fill="none"
                  />
                  <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z" />
                </svg>
                {t('gearPages.documents.uploading')}
              </span>
            ) : (
              t('gearPages.documents.upload')
            )}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
