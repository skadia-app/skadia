// Storage that no area needs: cells per kind in connected groups (with size,
// extent and the marker for data taken over from before the areas), and the
// intermediate files per kind with their purpose. Each group offers to create
// an area over it or to delete it; nothing is preselected for deletion. A
// deletion the next run has not carried out yet is marked and can be taken
// back.
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Trash2 } from 'lucide-react'
import {
  GEODATA_STORAGE_KEY,
  GEO_CLEANUP_INTERMEDIATE_KINDS,
  type GeoBBox,
  type GeoCleanupIntermediateKind,
  type GeoIntermediate,
  type GeoStorage,
  type GeoUnassignedGroup,
  withdrawGeodataCleanup,
  withdrawGeodataIntermediateCleanup,
} from '@/api/geodata'
import { useToast } from '@/lib/toast'
import { clampBBox, validateBBox } from './BBoxPicker'
import CleanupDialog, { type CleanupTarget, cellKindLabel, cleanupErrorText } from './CleanupDialog'
import { formatDateTime } from './geodataLabels'
import { fmtBytes } from '@/lib/format'

const buttonClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed whitespace-nowrap'

/** Cell ids shown in a group line before "and n more". */
const SHOWN_CELLS = 6

/** Kinds whose single cell covers everything: an area over them makes no sense. */
const GLOBAL_KINDS = new Set(['routing_landmarks'])

/** How "Gebiet hier anlegen …" opens the dialog for a group, or null when it cannot. */
export function areaPrefillFor(
  kind: string,
  group: GeoUnassignedGroup,
  maxSqDeg: number,
): { bbox: GeoBBox; clamped: boolean } | null {
  if (GLOBAL_KINDS.has(kind)) return null
  if (validateBBox(group.bbox, maxSqDeg) === null) return { bbox: group.bbox, clamped: false }
  const clamped = clampBBox(group.bbox, maxSqDeg)
  if (!clamped || validateBBox(clamped, maxSqDeg) !== null) return null
  return { bbox: clamped, clamped: true }
}

function isCleanupKind(kind: string): kind is GeoCleanupIntermediateKind {
  return (GEO_CLEANUP_INTERMEDIATE_KINDS as readonly string[]).includes(kind)
}

/** Cells of a group with a pending cleanup request. */
function requestedCells(group: GeoUnassignedGroup): string[] {
  return group.cleanup_requested ?? []
}

/** What a "Löschen zurücknehmen" takes back. */
type Withdrawal =
  { type: 'cells'; kind: string; cells: string[] } | { type: 'intermediate'; kind: GeoCleanupIntermediateKind }

/** How much a withdrawal took back: cells (or 1 for an intermediate kind) of those requested. */
interface WithdrawResult {
  withdrawn: number
  requested: number
}

const requestedClass =
  'inline-flex items-center gap-1 rounded bg-amber-50 dark:bg-amber-950/30 px-1.5 py-0.5 text-amber-800 dark:text-amber-200'

export interface UnassignedDataPanelProps {
  storage: GeoStorage
  /** Setting geodata.max_bbox_sq_deg. */
  maxSqDeg: number
  /** Areas can be added right now (features offered, server standard known, existing data taken over). */
  canCreateArea: boolean
  /** Deleting is refused while the existing data is being taken over. */
  actionsDisabled?: boolean
  onCreateArea: (bbox: GeoBBox, clamped: boolean) => void
}

export default function UnassignedDataPanel({
  storage,
  maxSqDeg,
  canCreateArea,
  actionsDisabled = false,
  onCreateArea,
}: UnassignedDataPanelProps) {
  const { t, i18n } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [target, setTarget] = useState<CleanupTarget | null>(null)
  const fmt = new Intl.NumberFormat(i18n.language || 'de', { maximumFractionDigits: 3, useGrouping: false })

  // The storage is reloaded inside the mutation, also after a failure (the
  // request may have been carried out meanwhile): the buttons stay locked
  // until the list shows the new state, so a second click cannot follow.
  const reloadStorage = () => queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
  const withdraw = useMutation({
    mutationFn: async (w: Withdrawal): Promise<WithdrawResult> => {
      try {
        if (w.type === 'cells') {
          const res = await withdrawGeodataCleanup(w.kind, w.cells)
          return { withdrawn: typeof res?.withdrawn === 'number' ? res.withdrawn : 0, requested: w.cells.length }
        }
        const res = await withdrawGeodataIntermediateCleanup(w.kind)
        return { withdrawn: res?.withdrawn === true ? 1 : 0, requested: 1 }
      } finally {
        await reloadStorage()
      }
    },
    onSuccess: ({ withdrawn, requested }) => {
      // Nothing taken back: a run deleted the files already, or the request was gone.
      if (withdrawn === 0) addToast({ type: 'warning', title: t('geodata.cleanup.withdrawnNothing') })
      else if (withdrawn < requested) {
        addToast({
          type: 'warning',
          title: t('geodata.cleanup.withdrawnPartly', { count: withdrawn, total: requested }),
        })
      } else addToast({ type: 'info', title: t('geodata.cleanup.withdrawn') })
    },
    onError: err =>
      addToast({
        type: 'error',
        title: t('geodata.cleanup.withdrawFailed'),
        message: cleanupErrorText(err),
        duration: 0,
      }),
  })

  const kinds = (storage.unassigned ?? []).filter(k => k.groups.length > 0)
  // A pending request stays listed even when its files are gone meanwhile.
  const intermediate = (storage.intermediate ?? []).filter(i => i.count > 0 || i.cleanup_request)

  const bboxText = (b: GeoBBox) =>
    t('geodata.cleanup.bbox', {
      w: fmt.format(b.min_lon),
      e: fmt.format(b.max_lon),
      s: fmt.format(b.min_lat),
      n: fmt.format(b.max_lat),
    })

  const cellsText = (cells: string[]) =>
    cells.length > SHOWN_CELLS
      ? t('geodata.cleanup.cellsMore', {
          cells: cells.slice(0, SHOWN_CELLS).join(', '),
          count: cells.length - SHOWN_CELLS,
        })
      : cells.join(', ')

  const intermediateLabel = (i: GeoIntermediate) =>
    t(`geodata.cleanup.intermediate.${i.kind}.label`, { defaultValue: i.kind })
  const intermediatePurpose = (i: GeoIntermediate) =>
    t(`geodata.cleanup.intermediate.${i.kind}.purpose`, { defaultValue: '' })

  return (
    <div className="space-y-5">
      <section className="space-y-2">
        <h3 className="text-sm font-medium text-neutral-800 dark:text-neutral-200">
          {t('geodata.cleanup.cellsHeading')}
        </h3>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.cleanup.cellsIntro')}</p>
        {kinds.length === 0 ? (
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.cleanup.noCells')}</p>
        ) : (
          kinds.map(k => (
            <div key={k.kind} className="space-y-1">
              <h4 className="text-xs font-semibold text-neutral-700 dark:text-neutral-300">{cellKindLabel(k.kind)}</h4>
              <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
                {k.groups.map(g => {
                  const prefill = areaPrefillFor(k.kind, g, maxSqDeg)
                  const key = `${k.kind}-${g.cells[0] ?? ''}-${g.cells.length}`
                  const requested = requestedCells(g)
                  const allRequested = requested.length > 0 && requested.length >= g.cells.length
                  const requestedAt = formatDateTime(g.cleanup_requested_at)
                  return (
                    <li key={key} className="flex flex-wrap items-start justify-between gap-3 py-2">
                      <div className="min-w-0 space-y-0.5 text-xs text-neutral-600 dark:text-neutral-400">
                        <p className="text-neutral-800 dark:text-neutral-200">
                          {t('geodata.cleanup.groupSummary', { count: g.cells.length, size: fmtBytes(g.bytes) })}
                          {' · '}
                          {bboxText(g.bbox)}
                        </p>
                        <p className="font-mono">{cellsText(g.cells)}</p>
                        {g.adopted && (
                          <p>
                            <span className="rounded bg-neutral-100 dark:bg-neutral-800 px-1.5 py-0.5">
                              {t('geodata.cleanup.adopted')}
                            </span>
                          </p>
                        )}
                        {requested.length > 0 && (
                          <p>
                            <span className={requestedClass}>
                              <Trash2 size={12} className="shrink-0" aria-hidden="true" />
                              {allRequested
                                ? t('geodata.cleanup.requestedGroup', { time: requestedAt })
                                : t('geodata.cleanup.requestedSome', {
                                    count: requested.length,
                                    total: g.cells.length,
                                    time: requestedAt,
                                  })}
                            </span>
                          </p>
                        )}
                        {requested.length > 0 && !allRequested && <p className="font-mono">{cellsText(requested)}</p>}
                        {prefill?.clamped && (
                          <p className="text-amber-700 dark:text-amber-400">{t('geodata.cleanup.tooLarge')}</p>
                        )}
                      </div>
                      <div className="flex shrink-0 gap-2">
                        {prefill && (
                          <button
                            type="button"
                            className={buttonClass}
                            disabled={!canCreateArea}
                            onClick={() => onCreateArea(prefill.bbox, prefill.clamped)}
                          >
                            {t('geodata.cleanup.createArea')}
                          </button>
                        )}
                        {requested.length > 0 && (
                          <button
                            type="button"
                            className={buttonClass}
                            disabled={actionsDisabled || withdraw.isPending}
                            aria-label={t('geodata.cleanup.withdrawGroupLabel', {
                              kind: cellKindLabel(k.kind),
                              count: requested.length,
                            })}
                            onClick={() => withdraw.mutate({ type: 'cells', kind: k.kind, cells: requested })}
                          >
                            {t('geodata.cleanup.withdraw')}
                          </button>
                        )}
                        <button
                          type="button"
                          className={buttonClass}
                          disabled={actionsDisabled || allRequested}
                          aria-label={t('geodata.cleanup.deleteGroupLabel', {
                            kind: cellKindLabel(k.kind),
                            count: g.cells.length,
                          })}
                          onClick={() => setTarget({ type: 'cells', kind: k.kind, group: g })}
                        >
                          {t('geodata.cleanup.delete')}
                        </button>
                      </div>
                    </li>
                  )
                })}
              </ul>
            </div>
          ))
        )}
      </section>

      <section className="space-y-2">
        <h3 className="text-sm font-medium text-neutral-800 dark:text-neutral-200">
          {t('geodata.cleanup.intermediateHeading')}
        </h3>
        {intermediate.length === 0 ? (
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.cleanup.noIntermediate')}</p>
        ) : (
          <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
            {intermediate.map(i => {
              const kind = i.kind
              const deletable = i.deletable && isCleanupKind(kind)
              const request = i.cleanup_request
              return (
                <li key={kind} className="flex flex-wrap items-start justify-between gap-3 py-2">
                  <div className="min-w-0 space-y-0.5 text-xs text-neutral-600 dark:text-neutral-400">
                    <p className="text-neutral-800 dark:text-neutral-200">
                      {intermediateLabel(i)}
                      {' · '}
                      {t('geodata.cleanup.filesSummary', { count: i.count, size: fmtBytes(i.bytes) })}
                    </p>
                    {intermediatePurpose(i) && <p>{intermediatePurpose(i)}</p>}
                    {request && (
                      <p>
                        <span className={requestedClass}>
                          <Trash2 size={12} className="shrink-0" aria-hidden="true" />
                          {t('geodata.cleanup.requestedFiles', {
                            count: request.count,
                            size: fmtBytes(request.bytes),
                            time: formatDateTime(request.requested_at),
                          })}
                        </span>
                      </p>
                    )}
                  </div>
                  {deletable && (
                    <div className="flex shrink-0 gap-2">
                      {request && (
                        <button
                          type="button"
                          className={buttonClass}
                          disabled={actionsDisabled || withdraw.isPending}
                          aria-label={t('geodata.cleanup.withdrawIntermediateLabel', { label: intermediateLabel(i) })}
                          onClick={() => withdraw.mutate({ type: 'intermediate', kind })}
                        >
                          {t('geodata.cleanup.withdraw')}
                        </button>
                      )}
                      <button
                        type="button"
                        className={buttonClass}
                        disabled={actionsDisabled || Boolean(request) || i.count === 0}
                        aria-label={t('geodata.cleanup.deleteIntermediateLabel', { label: intermediateLabel(i) })}
                        onClick={() => setTarget({ type: 'intermediate', item: { ...i, kind } })}
                      >
                        {t('geodata.cleanup.delete')}
                      </button>
                    </div>
                  )}
                </li>
              )
            })}
          </ul>
        )}
      </section>

      {target && <CleanupDialog target={target} onClose={() => setTarget(null)} />}
    </div>
  )
}
