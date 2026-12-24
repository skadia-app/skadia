// Confirmation before deleting data no area needs: a group of cells of one
// kind, or every file of one intermediate kind. The dialog names what goes
// (count, size, cells) and asks the server; the next run deletes. For
// intermediate files the server checks that the confirmed count and size
// still match; when they changed, the dialog shows the new figures and asks
// again.
import { useId, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertTriangle } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import { useToast } from '@/lib/toast'
import { i18n } from '@/i18n/i18n'
import {
  GEODATA_STORAGE_KEY,
  GEO_CLEANUP_ERRORS,
  GEO_CLEANUP_INTERMEDIATE_ERRORS,
  type GeoCleanupIntermediateKind,
  type GeoIntermediate,
  type GeoUnassignedGroup,
  geodataApiErrorCode,
  geodataApiErrorDetails,
  requestGeodataCleanup,
  requestGeodataIntermediateCleanup,
} from '@/api/geodata'
import { geodataApiErrorText } from './geodataLabels'
import { fmtBytes } from '@/lib/format'

export type CleanupTarget =
  | { type: 'cells'; kind: string; group: GeoUnassignedGroup }
  | { type: 'intermediate'; item: GeoIntermediate & { kind: GeoCleanupIntermediateKind } }

const CELL_ERROR_CODES = new Set<string>(Object.values(GEO_CLEANUP_ERRORS))

/** Codes after which the listing no longer matches the server: it is reloaded. */
const STALE_LIST_CODES = new Set<string>([
  GEO_CLEANUP_ERRORS.noRow,
  GEO_CLEANUP_ERRORS.desired,
  GEO_CLEANUP_INTERMEDIATE_ERRORS.listingChanged,
  GEO_CLEANUP_INTERMEDIATE_ERRORS.nothingToDelete,
])

/** The current listing a 409 `listing_changed` reports, or null. */
function changedListing(err: unknown): { count: number; bytes: number } | null {
  if (geodataApiErrorCode(err) !== GEO_CLEANUP_INTERMEDIATE_ERRORS.listingChanged) return null
  const details = geodataApiErrorDetails(err)
  const count = details?.count
  const bytes = details?.bytes
  return typeof count === 'number' && typeof bytes === 'number' ? { count, bytes } : null
}

/** Localized reason of a refused cleanup; a refused cell is named. */
export function cleanupErrorText(err: unknown): string {
  const code = geodataApiErrorCode(err)
  if (code && CELL_ERROR_CODES.has(code)) {
    const cell = geodataApiErrorDetails(err)?.cell
    return i18n.t(`geodata.cleanup.errors.${code}`, { cell: typeof cell === 'string' ? cell : '?' })
  }
  if (code === 'confirm_required') return i18n.t('geodata.cleanup.errors.confirm_required')
  if (code === GEO_CLEANUP_INTERMEDIATE_ERRORS.nothingToDelete) {
    return i18n.t('geodata.cleanup.errors.nothing_to_delete')
  }
  const changed = changedListing(err)
  if (changed) {
    return i18n.t('geodata.cleanup.errors.listing_changed', { count: changed.count, size: fmtBytes(changed.bytes) })
  }
  return geodataApiErrorText(err)
}

/** Label of a cell kind ("Routing-Kacheln"); the raw kind when unknown. */
export function cellKindLabel(kind: string): string {
  return i18n.t(`geodata.storage.kinds.${kind}`, { defaultValue: kind })
}

export default function CleanupDialog({ target, onClose }: { target: CleanupTarget; onClose: () => void }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  // The intermediate files the admin confirms: the listing shown, or the
  // current one after the server reported a change.
  const [files, setFiles] = useState(() =>
    target.type === 'intermediate' ? { count: target.item.count, bytes: target.item.bytes } : null,
  )

  const mutation = useMutation({
    mutationFn: async () => {
      if (target.type === 'cells') await requestGeodataCleanup(target.kind, target.group.cells)
      else await requestGeodataIntermediateCleanup(target.item.kind, files ?? target.item)
    },
    onSuccess: () => {
      addToast({ type: 'info', title: t('geodata.cleanup.requested') })
      queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
      onClose()
    },
    onError: err => {
      if (STALE_LIST_CODES.has(geodataApiErrorCode(err) ?? '')) {
        queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
      }
      const changed = changedListing(err)
      if (changed) setFiles(changed)
    },
  })
  const nothingLeft = geodataApiErrorCode(mutation.error) === GEO_CLEANUP_INTERMEDIATE_ERRORS.nothingToDelete

  let title: string
  let message: string
  let warning: string | null = null
  if (target.type === 'cells') {
    const kindLabel = cellKindLabel(target.kind)
    title = t('geodata.cleanup.cellsTitle', { kind: kindLabel })
    message = t('geodata.cleanup.cellsMessage', {
      count: target.group.cells.length,
      size: fmtBytes(target.group.bytes),
    })
    if (target.kind === 'dem_cell') warning = t('geodata.cleanup.elevationWarning')
  } else {
    const label = t(`geodata.cleanup.intermediate.${target.item.kind}.label`)
    title = t('geodata.cleanup.intermediateTitle', { label })
    message = t('geodata.cleanup.intermediateMessage', {
      count: files?.count ?? target.item.count,
      size: fmtBytes(files?.bytes ?? target.item.bytes),
    })
    if (target.item.kind === 'dem_source') warning = t('geodata.cleanup.demSourceWarning')
  }

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-lg" ariaLabelledBy={titleId}>
      <div className="space-y-4">
        <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {title}
        </h2>
        <p className="text-sm text-neutral-700 dark:text-neutral-300">{message}</p>
        {target.type === 'cells' && (
          <div>
            <p className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
              {t('geodata.cleanup.cellList')}
            </p>
            <p className="mt-1 max-h-28 overflow-y-auto rounded-md border border-neutral-200 dark:border-neutral-800 px-2 py-1 font-mono text-xs text-neutral-700 dark:text-neutral-300">
              {target.group.cells.join(', ')}
            </p>
          </div>
        )}
        {warning && (
          <p className="flex items-start gap-1.5 text-sm text-amber-700 dark:text-amber-400">
            <AlertTriangle size={15} className="mt-0.5 shrink-0" aria-hidden="true" />
            {warning}
          </p>
        )}
        {mutation.isError && (
          <p role="alert" className="text-sm text-red-700 dark:text-red-400">
            {cleanupErrorText(mutation.error)}
          </p>
        )}
        <div className="flex justify-end gap-2 pt-2">
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            disabled={mutation.isPending || nothingLeft}
            onClick={() => mutation.mutate()}
            className="cursor-pointer rounded-lg bg-red-600 px-4 py-2 text-sm font-medium text-white hover:bg-red-700 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {t('geodata.cleanup.confirm')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
