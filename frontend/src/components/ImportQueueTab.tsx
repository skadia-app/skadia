import { useState, useCallback, useRef } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { FileText } from 'lucide-react'
import type { TFunction } from 'i18next'
import {
  fetchImportQueue,
  assignQueueItem,
  patchQueueItem,
  deleteQueueItem,
  resolvePdfQueueItem,
  downloadQueueFile,
  resolveSettledSportConflicts,
  fetchIgnoredPhotoCount,
  clearIgnoredPhotos,
  type ImportQueueItem,
} from '@/api/importQueue'
import type { ActivityPreview } from '@/api/activitySummary'
import { fetchGear } from '@/api/gear'
import { importReasonLabel, importRequestReason, isPhotoQuestionClosed } from '@/lib/importDiagnostics'
import { isInvalidSportTupleError, resolveSportConflict } from '@/api/sportConflict'
import { fetchActivities } from '@/api/activities'
import { invalidateImportReview } from '@/lib/importReviewInvalidation'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtBytes, fmtDateCompact, fmtDateMedium, fmtDateTime } from '@/lib/format'
import { importSourceLabel } from '@/lib/importSource'
import { invalidateAfterSportAnswer } from '@/lib/sportConflictInvalidation'
import { sportLabel } from '@/lib/sportTaxonomy'
import {
  activitySportTuple,
  isSelectableSportConflictSource,
  sportConflictSourcePayload,
  sportConflictSourceTuple,
  sportConflictSources,
  sportConflictTupleLabel,
  sportConflictTuplesEqual,
  type SportConflictSide,
  type SportConflictSourceTuple,
} from '@/lib/sportConflict'
import { localeForLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useToast } from '@/lib/toast'
import AuthenticatedImage from '@/components/AuthenticatedImage'
import { ActivityPreviewSummary } from '@/components/ActivityPreviewSummary'
import ConfirmModal from '@/components/ConfirmModal'
import DocumentPreviewPanel from '@/components/DocumentPreviewPanel'
import { skippedScopesToast } from '@/components/ScopeCheckboxList'
import { SportChoiceCard } from '@/components/SportChoiceCard'
import SportConflictModal from '@/components/SportConflictModal'
import { Pill } from '@/components/ui/Pill'
import {
  importQueueFilters,
  importQueueView,
  type ImportQueueFilter,
  type ImportQueueSort,
} from '@/lib/importQueueView'

const KNOWN_ITEM_TYPES: readonly ImportQueueItem['item_type'][] = [
  'image_no_exif',
  'image_ambiguous',
  'image_no_match',
  'pdf_untyped',
  'duplicate',
  'import_error',
  'sport_conflict',
]

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function isKnownItemType(type: string): type is ImportQueueItem['item_type'] {
  return KNOWN_ITEM_TYPES.includes(type as ImportQueueItem['item_type'])
}

function itemTypeLabel(type: ImportQueueItem['item_type'], t: TFunction): string {
  const key = isKnownItemType(type) ? `importQueue.itemTypes.${type}` : 'importQueue.itemTypes.unknown'
  return t(key)
}

function itemTypeBadgeColor(type: ImportQueueItem['item_type']): string {
  const colors: Record<ImportQueueItem['item_type'], string> = {
    image_no_exif: 'bg-blue-100 text-blue-700 dark:bg-blue-900/30 dark:text-blue-300',
    image_ambiguous: 'bg-purple-100 text-purple-700 dark:bg-purple-900/30 dark:text-purple-300',
    image_no_match: 'bg-sky-100 text-sky-700 dark:bg-sky-900/30 dark:text-sky-300',
    pdf_untyped: 'bg-yellow-100 text-yellow-700 dark:bg-yellow-900/30 dark:text-yellow-300',
    duplicate: 'bg-orange-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-300',
    import_error: 'bg-red-100 text-red-700 dark:bg-red-900/30 dark:text-red-300',
    sport_conflict: 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300',
  }
  return colors[type] ?? 'bg-neutral-100 text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300'
}

function isImageQueueItem(item: ImportQueueItem): boolean {
  return (
    item.item_type === 'image_no_exif' || item.item_type === 'image_ambiguous' || item.item_type === 'image_no_match'
  )
}

// ---------------------------------------------------------------------------
// Activity search dropdown (shared)
// ---------------------------------------------------------------------------

/** What stands in the search field, and the activity if it was picked from the list. */
interface ActivitySearch {
  text: string
  activityId: string
}

const EMPTY_SEARCH: ActivitySearch = { text: '', activityId: '' }

interface ActivitySearchDropdownProps {
  value: ActivitySearch
  /** Also called while the user types, which drops the activity picked before. */
  onChange: (search: ActivitySearch) => void
  placeholder?: string
}

function ActivitySearchDropdown({ value, onChange, placeholder }: ActivitySearchDropdownProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const locale = localeForLanguage(language)
  const query = value.activityId ? '' : value.text
  const [open, setOpen] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  const { data } = useQuery({
    queryKey: ['activities-search', query],
    queryFn: () => fetchActivities(undefined, 10, 'started_at', 'desc', query ? { search: query } : undefined),
    staleTime: 30_000,
  })

  const activities = data?.activities ?? []

  return (
    <div
      className="relative"
      onBlur={event => {
        if (!event.currentTarget.contains(event.relatedTarget)) setOpen(false)
      }}
      onKeyDown={event => {
        if (event.key === 'Escape') setOpen(false)
      }}
    >
      <input
        ref={inputRef}
        type="text"
        value={value.text}
        onChange={e => {
          onChange({ text: e.target.value, activityId: '' })
          setOpen(true)
        }}
        onFocus={() => setOpen(true)}
        placeholder={placeholder ?? t('importQueue.activitySearchPlaceholder')}
        aria-label={placeholder ?? t('importQueue.activitySearchPlaceholder')}
        className="w-full rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-1.5 text-sm text-neutral-900 dark:text-neutral-100 placeholder-neutral-400 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT"
      />
      {open && activities.length > 0 && (
        <div className="absolute z-50 mt-1 w-full rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 shadow-lg overflow-hidden">
          {activities.map(a => (
            <button
              key={a.id}
              type="button"
              // Not every browser focuses a clicked button. The list must not close before the click.
              onMouseDown={event => event.preventDefault()}
              onClick={() => {
                const title = displayActivityTitle(a, sportLabel(a.sport_type, a.sub_type, { language }))
                onChange({ text: title, activityId: a.id })
                inputRef.current?.focus()
                setOpen(false)
              }}
              className="cursor-pointer w-full px-3 py-2 text-left text-sm hover:bg-neutral-50 dark:hover:bg-neutral-800 text-neutral-800 dark:text-neutral-200 truncate"
            >
              {displayActivityTitle(a, sportLabel(a.sport_type, a.sub_type, { language }))}
              <span className="ml-2 text-xs text-neutral-400">
                {a.started_at ? fmtDateCompact(a.started_at, a.timezone, locale) : ''}
              </span>
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Individual item renderers
// ---------------------------------------------------------------------------

interface ItemProps {
  item: ImportQueueItem
  onRefresh: () => void
}

function QueueImagePreview({ item }: { item: ImportQueueItem }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const thumbUrl = `/api/v1/import-queue/${item.id}/thumb`
  const previewUrl = `/api/v1/import-queue/${item.id}/preview`

  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        className="group flex w-full flex-col gap-2 rounded-lg border border-neutral-200 bg-neutral-50 p-2 text-left transition-colors hover:border-accent-DEFAULT/70 hover:bg-orange-50/40 dark:border-neutral-800 dark:bg-neutral-950 dark:hover:border-accent-DEFAULT/70 dark:hover:bg-orange-950/10 sm:w-64"
        aria-label={t('importQueue.imagePreview.enlargeLabel', { filename: item.filename })}
      >
        <span className="flex h-40 w-full items-center justify-center overflow-hidden rounded-md bg-white dark:bg-neutral-900">
          <AuthenticatedImage src={thumbUrl} alt={item.filename} className="h-full w-full object-contain" />
        </span>
        <span className="text-xs font-medium text-accent-DEFAULT group-hover:underline">
          {t('importQueue.imagePreview.enlarge')}
        </span>
      </button>

      {open && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/75 p-4"
          role="dialog"
          aria-modal="true"
          aria-label={t('importQueue.imagePreview.dialogLabel')}
          onClick={event => {
            if (event.target === event.currentTarget) setOpen(false)
          }}
        >
          <div className="flex max-h-[92vh] max-w-[92vw] flex-col gap-3 rounded-lg bg-white p-3 shadow-2xl dark:bg-neutral-950">
            <div className="flex items-center justify-between gap-4">
              <p className="truncate text-sm font-medium text-neutral-900 dark:text-neutral-100">{item.filename}</p>
              <button
                type="button"
                onClick={() => setOpen(false)}
                className="cursor-pointer rounded-lg border border-neutral-200 px-3 py-1.5 text-sm text-neutral-600 transition-colors hover:bg-neutral-100 dark:border-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-900"
              >
                {t('common.close')}
              </button>
            </div>
            <div className="flex min-h-0 items-center justify-center overflow-auto rounded-md bg-neutral-50 dark:bg-neutral-900">
              <AuthenticatedImage
                src={previewUrl}
                fallbackSrc={thumbUrl}
                alt={item.filename}
                className="max-h-[78vh] max-w-[88vw] object-contain"
              />
            </div>
          </div>
        </div>
      )}
    </>
  )
}

function QueueActionError({ error }: { error: unknown }) {
  const { t } = useTranslation()
  if (!error) return null
  return (
    <p role="alert" className="text-xs text-red-600 dark:text-red-400">
      {importReasonLabel(importRequestReason(error), t)}
    </p>
  )
}

/** Assigns or discards a waiting photo. One that was closed elsewhere leaves the list with a note. */
function PhotoAnswer({ item, activityId, onRefresh }: ItemProps & { activityId: string }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const onError = (error: unknown) => {
    if (!isPhotoQuestionClosed(error)) return
    addToast({ type: 'info', title: t('importQueue.errors.photoQuestionClosed') })
    onRefresh()
  }
  const assignMutation = useMutation({
    mutationFn: () => assignQueueItem(item.id, activityId),
    onSuccess: onRefresh,
    onError,
  })
  const dismissMutation = useMutation({
    mutationFn: () => deleteQueueItem(item.id),
    onSuccess: onRefresh,
    onError,
  })
  const error = assignMutation.error ?? dismissMutation.error

  return (
    <>
      <div className="flex gap-2">
        <button
          onClick={() => assignMutation.mutate()}
          disabled={!activityId || assignMutation.isPending}
          className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {assignMutation.isPending ? t('importQueue.actions.assigning') : t('importQueue.actions.assign')}
        </button>
        <button
          onClick={() => dismissMutation.mutate()}
          disabled={dismissMutation.isPending}
          className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {t('importQueue.actions.discard')}
        </button>
      </div>
      <QueueActionError error={isPhotoQuestionClosed(error) ? null : error} />
    </>
  )
}

function ImageNoExifItem({ item, onRefresh }: ItemProps) {
  const { t } = useTranslation()
  const [search, setSearch] = useState(EMPTY_SEARCH)

  return (
    <div className="space-y-3">
      <div className="flex items-start gap-3">
        <div className="flex-1 min-w-0">
          <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">{item.filename}</p>
          {item.file_size && <p className="text-xs text-neutral-400">{fmtBytes(item.file_size)}</p>}
          {item.item_type === 'image_no_exif' && (
            <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
              {t('importQueue.messages.missingExif')}
            </p>
          )}
        </div>
      </div>
      <ActivitySearchDropdown
        value={search}
        onChange={setSearch}
        placeholder={t('importQueue.selectActivityPlaceholder')}
      />
      <PhotoAnswer item={item} activityId={search.activityId} onRefresh={onRefresh} />
    </div>
  )
}

function ImageAmbiguousItem({ item, onRefresh }: ItemProps) {
  const { t, i18n } = useTranslation()
  const locale = localeForLanguage(supportedLanguageFrom(i18n.language))
  const [suggestedId, setSuggestedId] = useState('')
  const [search, setSearch] = useState(EMPTY_SEARCH)

  const candidates = item.metadata?.ambiguous_candidates ?? []
  // Forget a suggestion that disappeared, even if a later refresh brings it back.
  const currentSuggestion = candidates.some(c => c.activity_id === suggestedId) ? suggestedId : ''
  if (suggestedId !== currentSuggestion) setSuggestedId(currentSuggestion)
  const selectedActivityId = search.activityId || currentSuggestion

  return (
    <div className="space-y-3">
      <div>
        <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">{item.filename}</p>
        {item.file_size && <p className="text-xs text-neutral-400">{fmtBytes(item.file_size)}</p>}
      </div>
      {candidates.length > 0 && (
        <div role="group" aria-label={t('importQueue.possibleActivities')} className="space-y-1">
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('importQueue.possibleActivities')}</p>
          {candidates.map(c => (
            <button
              key={c.activity_id}
              type="button"
              aria-pressed={selectedActivityId === c.activity_id}
              onClick={() => {
                setSuggestedId(c.activity_id)
                setSearch(EMPTY_SEARCH)
              }}
              className={`flex w-full cursor-pointer flex-wrap items-baseline gap-x-2 rounded-lg border px-3 py-1.5 text-left text-xs transition-colors focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:outline-none ${
                selectedActivityId === c.activity_id
                  ? 'bg-accent-DEFAULT/10 border-accent-DEFAULT text-accent-DEFAULT'
                  : 'border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 text-neutral-700 dark:text-neutral-300'
              }`}
            >
              <span className="min-w-0 break-words">{c.activity_title || t('common.untitled')}</span>
              <span className="text-neutral-500 dark:text-neutral-400">
                {fmtDateTime(c.started_at, c.timezone, locale)}
              </span>
            </button>
          ))}
        </div>
      )}
      <ActivitySearchDropdown
        value={search}
        onChange={changed => {
          setSuggestedId('')
          setSearch(changed)
        }}
        placeholder={candidates.length > 0 ? t('importQueue.otherActivityPlaceholder') : undefined}
      />
      <PhotoAnswer item={item} activityId={selectedActivityId} onRefresh={onRefresh} />
    </div>
  )
}

const PDF_TYPES = ['receipt', 'invoice', 'other'] as const

type PdfType = (typeof PDF_TYPES)[number]

function PdfUntypedItem({ item, onRefresh }: ItemProps) {
  const { t } = useTranslation()
  const [pdfType, setPdfType] = useState<PdfType>('other')
  const [previewOpen, setPreviewOpen] = useState(false)
  const [gearId, setGearId] = useState('')

  const { data: gearList = [], isLoading: isLoadingGear } = useQuery({
    queryKey: ['gear-list'],
    queryFn: () => fetchGear(false),
  })
  const activeGear = gearList.filter(g => !g.is_retired)

  const categorizeMutation = useMutation({
    mutationFn: () =>
      resolvePdfQueueItem(item.id, {
        doc_type: pdfType,
        gear_id: gearId,
      }),
    onSuccess: onRefresh,
  })

  const dismissMutation = useMutation({
    mutationFn: () => deleteQueueItem(item.id),
    onSuccess: onRefresh,
  })

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <div className="min-w-0">
          <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">{item.filename}</p>
          {item.file_size && <p className="text-xs text-neutral-400">{fmtBytes(item.file_size)}</p>}
        </div>
        <button
          type="button"
          onClick={() => setPreviewOpen(true)}
          className="inline-flex cursor-pointer items-center gap-1.5 rounded-lg border border-neutral-300 px-3 py-1.5 text-xs text-neutral-700 transition-colors hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          <FileText className="h-3.5 w-3.5" aria-hidden="true" />
          {t('importQueue.actions.viewPdf')}
        </button>
      </div>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('importQueue.messages.pdfUntyped')}</p>
      <div className="flex gap-2 flex-wrap">
        {PDF_TYPES.map(type => (
          <button
            key={type}
            type="button"
            onClick={() => setPdfType(type)}
            className={`cursor-pointer px-3 py-1 rounded-full text-xs font-medium transition-colors ${
              pdfType === type
                ? 'bg-accent-DEFAULT text-white'
                : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-200 dark:hover:bg-neutral-700'
            }`}
          >
            {t(`importQueue.pdfTypes.${type}`)}
          </button>
        ))}
      </div>
      <select
        value={gearId}
        onChange={e => setGearId(e.target.value)}
        disabled={isLoadingGear}
        className="w-full rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-1.5 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
      >
        <option value="">{isLoadingGear ? t('importQueue.gearLoading') : t('activityGear.choose')}</option>
        {activeGear.map(gear => (
          <option key={gear.id} value={gear.id}>
            {gear.name}
          </option>
        ))}
      </select>
      <div className="flex gap-2">
        <button
          onClick={() => categorizeMutation.mutate()}
          disabled={categorizeMutation.isPending || !gearId}
          className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {categorizeMutation.isPending ? t('importQueue.actions.saving') : t('importQueue.actions.categorize')}
        </button>
        <button
          onClick={() => dismissMutation.mutate()}
          disabled={dismissMutation.isPending}
          className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {t('importQueue.actions.discard')}
        </button>
      </div>
      <QueueActionError error={categorizeMutation.error ?? dismissMutation.error} />
      {previewOpen && (
        <DocumentPreviewPanel
          documentId={item.id}
          contentType="application/pdf"
          filename={item.filename}
          details={item.file_size ? fmtBytes(item.file_size) : undefined}
          load={() => downloadQueueFile(item.id)}
          onClose={() => setPreviewOpen(false)}
        />
      )}
    </div>
  )
}

function DuplicateItem({ item, onRefresh }: ItemProps) {
  const { t } = useTranslation()
  const dismissMutation = useMutation({
    mutationFn: () => patchQueueItem(item.id, { status: 'dismissed' }),
    onSuccess: onRefresh,
  })

  const deleteMutation = useMutation({
    mutationFn: () => deleteQueueItem(item.id),
    onSuccess: onRefresh,
  })

  return (
    <div className="space-y-3">
      <div>
        <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">{item.filename}</p>
        {!item.activity_summary && item.metadata?.duplicate_of_title && (
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
            {t('importQueue.duplicateOf')}{' '}
            {item.metadata.duplicate_of ? (
              <Link
                to={`/activities/${item.metadata.duplicate_of}`}
                target="_blank"
                rel="noreferrer"
                className="text-accent-DEFAULT hover:underline"
              >
                {item.metadata.duplicate_of_title}
              </Link>
            ) : (
              <span>{item.metadata.duplicate_of_title}</span>
            )}
          </p>
        )}
      </div>
      {item.activity_summary && (
        <div className="space-y-2">
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('importQueue.duplicateOf')}</p>
          <ActivityPreviewSummary activity={item.activity_summary} showSport linked />
        </div>
      )}
      <div className="flex gap-2 flex-wrap">
        <button
          onClick={() => dismissMutation.mutate()}
          disabled={dismissMutation.isPending}
          className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 border border-neutral-200 dark:border-neutral-700 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {t('importQueue.actions.keep')}
        </button>
        <button
          onClick={() => deleteMutation.mutate()}
          disabled={deleteMutation.isPending}
          className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-900/20 border border-red-200 dark:border-red-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {deleteMutation.isPending ? t('importQueue.actions.deleting') : t('importQueue.actions.delete')}
        </button>
      </div>
      <QueueActionError error={dismissMutation.error ?? deleteMutation.error} />
    </div>
  )
}

function ImportErrorItem({ item, onRefresh }: ItemProps) {
  const { t } = useTranslation()
  const dismissMutation = useMutation({
    mutationFn: () => deleteQueueItem(item.id),
    onSuccess: onRefresh,
  })

  return (
    <div className="space-y-3">
      <div>
        <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">{item.filename}</p>
        {item.metadata?.error && (
          <p className="text-xs text-red-600 dark:text-red-400 mt-0.5 break-words">
            {importReasonLabel(item.metadata.error, t)}
          </p>
        )}
        <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
          {t('importQueue.messages.importErrorHint')}
        </p>
      </div>
      <div className="flex gap-2">
        <button
          onClick={() => dismissMutation.mutate()}
          disabled={dismissMutation.isPending}
          className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          {t('importQueue.actions.discard')}
        </button>
      </div>
      <QueueActionError error={dismissMutation.error} />
    </div>
  )
}

// ---------------------------------------------------------------------------
// Sport conflict item
// ---------------------------------------------------------------------------

function SportConflictItem({ item, onRefresh }: ItemProps) {
  return item.activity_summary ? (
    <SportConflictQuestion item={item} activity={item.activity_summary} />
  ) : (
    <OrphanedSportConflict item={item} onRefresh={onRefresh} />
  )
}

/** Nobody can answer for an activity that is gone, only the entry itself can be removed. */
function OrphanedSportConflict({ item, onRefresh }: ItemProps) {
  const { t } = useTranslation()
  const deleteMutation = useMutation({
    mutationFn: () => deleteQueueItem(item.id),
    onSuccess: onRefresh,
  })

  return (
    <div className="space-y-3">
      <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('importQueue.messages.activityGone')}</p>
      <button
        type="button"
        onClick={() => deleteMutation.mutate()}
        disabled={deleteMutation.isPending}
        className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
      >
        {deleteMutation.isPending ? t('importQueue.actions.discarding') : t('importQueue.actions.discard')}
      </button>
      <QueueActionError error={deleteMutation.error} />
    </div>
  )
}

function SportConflictQuestion({ item, activity }: { item: ImportQueueItem; activity: ActivityPreview }) {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const language = supportedLanguageFrom(i18n.language)
  const { addToast } = useToast()
  const onAnswered = () => invalidateAfterSportAnswer(queryClient, activity.id)
  // Legacy items may carry only one side; each present side stays choosable.
  const tuples: Record<SportConflictSide, SportConflictSourceTuple | null> = {
    platform: sportConflictSourceTuple(item.metadata, 'platform', activity),
    file: sportConflictSourceTuple(item.metadata, 'file', activity),
  }
  const sources = sportConflictSources(item.metadata, activity)
  // Source whose tuple needs refining in the sport picker dialog.
  const [pickerSide, setPickerSide] = useState<SportConflictSide | null>(null)

  const resolveMutation = useMutation({
    // Without a side the conflict is cleared and the imported sport is kept.
    mutationFn: async (side?: SportConflictSide) => {
      const tuple = side ? tuples[side] : null
      return resolveSportConflict(activity.id, tuple ? sportConflictSourcePayload(tuple) : undefined)
    },
    onSuccess: ({ skipped_scopes }) => {
      const notice = skippedScopesToast(t('activityActions.recomputeAll'), skipped_scopes)
      if (notice) addToast(notice)
      return onAnswered()
    },
    onError: (err, side) => {
      if (side && isInvalidSportTupleError(err)) {
        // The conflict stays pending; let the user pick a specific sport.
        addToast({
          type: 'error',
          title: t('importQueue.errors.resolveConflictFailed'),
          message: t('importQueue.errors.invalidSportTuple'),
          duration: 0,
        })
        setPickerSide(side)
        return
      }
      addToast({
        type: 'error',
        title: t('importQueue.errors.resolveConflictFailed'),
        message: importReasonLabel(importRequestReason(err), t),
        duration: 0,
      })
    },
  })

  const isPending = resolveMutation.isPending

  // Both sources report the same complete tuple: one answer for both.
  const isSameTuple = sources ? sportConflictTuplesEqual(sources.platform, sources.file) : false

  const currentTuple = activitySportTuple(activity)

  const platformLabel = importSourceLabel(item.metadata?.platform_source, t)
  const fileLabel = importSourceLabel(item.metadata?.file_source, t)

  // A non-selectable source tuple would be rejected by the API, so its card
  // opens the sport picker on that sport family instead of applying it.
  const renderChoice = (side: SportConflictSide, caption: string) => {
    const tuple = tuples[side]
    if (!tuple) return null
    const opensPicker = !isSelectableSportConflictSource(tuple)
    return (
      <SportChoiceCard
        caption={caption}
        sport={sportConflictTupleLabel(tuple, language)}
        hint={opensPicker ? t('activityOperations.sportConflict.chooseSpecificSport') : undefined}
        disabled={isPending}
        onClick={() => (opensPicker ? setPickerSide(side) : resolveMutation.mutate(side))}
      />
    )
  }

  return (
    <div className="space-y-3">
      <ActivityPreviewSummary activity={activity} linked />

      {item.settled ? (
        <>
          <p className="text-sm text-neutral-600 dark:text-neutral-400">
            {t('importQueue.messages.settledConflict')}{' '}
            <span className="font-medium text-neutral-900 dark:text-neutral-100">
              {sportConflictTupleLabel(currentTuple, language)}
            </span>
          </p>
          <button
            type="button"
            onClick={() => resolveMutation.mutate(undefined)}
            disabled={isPending}
            className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
          >
            {isPending ? t('importQueue.actions.resolving') : t('importQueue.actions.resolve')}
          </button>
        </>
      ) : (
        <div role="group" aria-label={t('importQueue.messages.whichSport')} className="space-y-2">
          <p className="text-sm text-neutral-700 dark:text-neutral-300">{t('importQueue.messages.whichSport')}</p>
          <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
            {renderChoice('platform', isSameTuple ? `${platformLabel} · ${fileLabel}` : platformLabel)}
            {!isSameTuple && renderChoice('file', fileLabel)}
            <SportChoiceCard
              className="max-sm:col-span-2"
              caption={t('activityOperations.sportConflict.keepCurrent')}
              sport={sportConflictTupleLabel(currentTuple, language)}
              disabled={isPending}
              onClick={() => resolveMutation.mutate(undefined)}
            />
          </div>
        </div>
      )}

      {pickerSide && (
        <SportConflictModal
          activity={{ ...activity, sport_conflict: item.metadata, sport_conflict_pending: true }}
          open
          initialFocusSide={pickerSide}
          onClose={() => setPickerSide(null)}
          onResolved={onAnswered}
        />
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Fallback for unrecognised item types (e.g. blob-dragged images, future types)
// ---------------------------------------------------------------------------

function FallbackItem({ item, onRefresh }: ItemProps) {
  const { t } = useTranslation()
  const dismissMutation = useMutation({
    mutationFn: () => deleteQueueItem(item.id),
    onSuccess: onRefresh,
  })

  return (
    <div className="space-y-3">
      {item.filename ? (
        <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">{item.filename}</p>
      ) : (
        <p className="text-xs text-neutral-400 italic">{t('importQueue.noFilename')}</p>
      )}
      <p className="text-xs text-neutral-500">{t('importQueue.messages.unsupportedItem')}</p>
      <button
        onClick={() => dismissMutation.mutate()}
        disabled={dismissMutation.isPending}
        className="cursor-pointer px-3 py-1.5 rounded-lg text-xs font-medium text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {dismissMutation.isPending ? t('importQueue.actions.discarding') : t('importQueue.actions.discard')}
      </button>
      <QueueActionError error={dismissMutation.error} />
    </div>
  )
}

// ---------------------------------------------------------------------------
// Queue item card
// ---------------------------------------------------------------------------

function QueueItemCard({ item, onRefresh }: ItemProps) {
  const { t, i18n } = useTranslation()
  const locale = localeForLanguage(supportedLanguageFrom(i18n.language))
  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-4 space-y-3">
      <div className="flex items-center gap-2">
        <span
          className={`inline-flex items-center px-2 py-0.5 rounded-full text-[11px] font-medium ${itemTypeBadgeColor(item.item_type)}`}
        >
          {itemTypeLabel(item.item_type, t)}
        </span>
        <span className="ml-auto text-xs text-neutral-500 dark:text-neutral-400">
          {t('importQueue.importedOn', { date: fmtDateMedium(item.created_at, null, locale) })}
        </span>
      </div>

      <div className={isImageQueueItem(item) ? 'flex flex-col gap-4 lg:flex-row' : undefined}>
        {isImageQueueItem(item) && <QueueImagePreview item={item} />}
        <div className="min-w-0 flex-1">
          {(item.item_type === 'image_no_exif' || item.item_type === 'image_no_match') && (
            <ImageNoExifItem item={item} onRefresh={onRefresh} />
          )}
          {item.item_type === 'image_ambiguous' && <ImageAmbiguousItem item={item} onRefresh={onRefresh} />}
          {item.item_type === 'pdf_untyped' && <PdfUntypedItem item={item} onRefresh={onRefresh} />}
          {item.item_type === 'duplicate' && <DuplicateItem item={item} onRefresh={onRefresh} />}
          {item.item_type === 'import_error' && <ImportErrorItem item={item} onRefresh={onRefresh} />}
          {item.item_type === 'sport_conflict' && <SportConflictItem item={item} onRefresh={onRefresh} />}
          {!isKnownItemType(item.item_type) && <FallbackItem item={item} onRefresh={onRefresh} />}
        </div>
      </div>
    </div>
  )
}

/** Photos imports no longer ask about, and the way to be asked again. */
function IgnoredPhotos({ className = '' }: { className?: string }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState(false)
  const { data: count = 0 } = useQuery({
    queryKey: ['import-queue-ignored-photos'],
    queryFn: fetchIgnoredPhotoCount,
    staleTime: 30_000,
  })
  const clearMutation = useMutation({
    mutationFn: clearIgnoredPhotos,
    onSuccess: () => {
      addToast({ type: 'success', title: t('importQueue.ignoredPhotos.done') })
      return queryClient.invalidateQueries({ queryKey: ['import-queue-ignored-photos'] })
    },
    onSettled: () => setConfirming(false),
  })
  if (count === 0) return null

  return (
    <div
      className={`flex flex-wrap items-center gap-x-3 gap-y-2 text-sm text-neutral-600 dark:text-neutral-400 ${className}`}
    >
      <span>{t('importQueue.ignoredPhotos.hint', { count })}</span>
      <button
        type="button"
        onClick={() => {
          clearMutation.reset()
          setConfirming(true)
        }}
        className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1.5 text-xs text-neutral-700 transition-colors hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
      >
        {t('importQueue.ignoredPhotos.action')}
      </button>
      <QueueActionError error={clearMutation.error} />
      {confirming && (
        <ConfirmModal
          title={t('importQueue.ignoredPhotos.confirmTitle')}
          message={t('importQueue.ignoredPhotos.confirmMessage')}
          confirmLabel={t('importQueue.ignoredPhotos.action')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          isPending={clearMutation.isPending}
          onConfirm={() => clearMutation.mutate()}
          onClose={() => setConfirming(false)}
        />
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Main export
// ---------------------------------------------------------------------------

export default function ImportQueueTab() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [filter, setFilter] = useState<ImportQueueFilter>('all')
  const [sort, setSort] = useState<ImportQueueSort>('importDate')
  const [confirmSettled, setConfirmSettled] = useState(false)

  const {
    data: items = [],
    isLoading,
    isError,
    refetch,
  } = useQuery({
    queryKey: ['import-queue'],
    queryFn: () => fetchImportQueue('pending'),
    staleTime: 30_000,
  })

  const onRefresh = useCallback(() => invalidateImportReview(queryClient), [queryClient])

  const settledMutation = useMutation({
    mutationFn: () => resolveSettledSportConflicts(),
    onSuccess: count => addToast({ type: 'success', title: t('importQueue.settled.done', { count }) }),
    onError: err =>
      addToast({
        type: 'error',
        title: t('importQueue.errors.resolveConflictFailed'),
        message: importReasonLabel(importRequestReason(err), t),
        duration: 0,
      }),
    // A failure can come after some of the entries are closed.
    onSettled: () => {
      setConfirmSettled(false)
      invalidateAfterSportAnswer(queryClient)
    },
  })

  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-12 text-neutral-400 text-sm">{t('importQueue.loading')}</div>
    )
  }

  if (isError) {
    return (
      <div className="flex items-center justify-center py-12 text-red-500 text-sm">
        {t('importQueue.errors.loadFailed')}
        <button onClick={() => refetch()} className="cursor-pointer ml-2 underline">
          {t('common.retry')}
        </button>
      </div>
    )
  }

  if (items.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center py-16 text-neutral-400 space-y-2">
        <svg className="w-10 h-10" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth="1.5">
          <path strokeLinecap="round" strokeLinejoin="round" d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" />
        </svg>
        <p className="text-sm font-medium">{t('importQueue.emptyTitle')}</p>
        <p className="text-xs">{t('importQueue.emptyDescription')}</p>
        <IgnoredPhotos className="justify-center pt-4" />
      </div>
    )
  }

  const filters = importQueueFilters(items)
  // The last entry of the chosen type may be done by now.
  const activeFilter = filters.some(entry => entry.filter === filter) ? filter : 'all'
  const shown = importQueueView(items, activeFilter, sort)
  const settledCount = shown.filter(item => item.settled).length

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <p className="text-sm text-neutral-500 dark:text-neutral-400">
          {t('importQueue.pendingCount', { count: items.length })}
        </p>
        {items.length > 1 && (
          <select
            value={sort}
            onChange={e => setSort(e.target.value as ImportQueueSort)}
            aria-label={t('importQueue.sort.label')}
            className="cursor-pointer rounded-lg border border-neutral-300 bg-white px-2 py-1.5 text-sm text-neutral-700 focus:ring-2 focus:ring-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-300"
          >
            <option value="importDate">{t('importQueue.sort.importDate')}</option>
            <option value="activityDate">{t('importQueue.sort.activityDate')}</option>
          </select>
        )}
      </div>

      {/* "All" and a single type would show the same entries. */}
      {filters.length > 2 && (
        <div role="group" aria-label={t('importQueue.filters.label')} className="flex flex-wrap gap-2">
          {filters.map(entry => (
            <Pill
              key={entry.filter}
              active={entry.filter === activeFilter}
              ariaPressed={entry.filter === activeFilter}
              onClick={() => setFilter(entry.filter)}
            >
              {t(`importQueue.filters.${entry.filter}`)}
              <span className="font-normal tabular-nums opacity-70">{entry.count}</span>
            </Pill>
          ))}
        </div>
      )}

      {settledCount > 1 && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 text-sm text-neutral-600 dark:text-neutral-400">
          <span>{t('importQueue.settled.hint', { count: settledCount })}</span>
          <button
            type="button"
            onClick={() => setConfirmSettled(true)}
            className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1.5 text-xs text-neutral-700 transition-colors hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            {t('importQueue.settled.action')}
          </button>
        </div>
      )}

      {shown.map(item => (
        <QueueItemCard key={item.id} item={item} onRefresh={onRefresh} />
      ))}

      <IgnoredPhotos />

      {confirmSettled && (
        <ConfirmModal
          title={t('importQueue.settled.confirmTitle')}
          message={t('importQueue.settled.confirmMessage')}
          confirmLabel={t('importQueue.settled.action')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          isPending={settledMutation.isPending}
          onConfirm={() => settledMutation.mutate()}
          onClose={() => setConfirmSettled(false)}
        />
      )}
    </div>
  )
}
