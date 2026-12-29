import { useId, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { Pencil } from 'lucide-react'
import type { PlannedRoute } from '@/api/routes'
import { useCapabilities } from '@/hooks/useCapabilities'
import type { GpxControls } from '@/hooks/useGpxPreview'
import type { GpxSaveEntry, GpxSaveResult } from '@/hooks/useGpxRouteSaves'
import { buildGpxRoute, gpxMetadataError, suggestGpxMetadata } from '@/hooks/routePlanner/gpxRoute'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { featureAvailable, featureMissing } from '@/lib/deploymentCapabilities'
import {
  changeChoice,
  selectedLines,
  singleSelectedLine,
  type GpxSelection,
  type GpxDetails,
} from '@/lib/gpx/selection'
import type { GpxLine } from '@/lib/gpx/preview'
import { OPEN_SPORT_TYPE, sportDetailLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { RouteNameField, RouteSportField, RouteElectricField } from './route-planner/RouteMetadataForm'
import { ModalHeader } from './ui/ModalHeader'
import { ModalShell } from './ui/ModalShell'

const link =
  'cursor-pointer py-1 text-sm font-medium text-accent-DEFAULT hover:underline disabled:cursor-not-allowed disabled:opacity-50'
const primary =
  'cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-1.5 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50'
const secondary =
  'cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-50'

interface Props {
  controls: GpxControls
  selection: GpxSelection
  onEditInPlanner?: (draft: PlannedRoute, selection: GpxSelection) => void
}

function complete(result?: GpxSaveResult) {
  return result?.kind === 'saved' || result?.kind === 'changed'
}

export function GpxResultLabel({ result }: { result?: GpxSaveResult }) {
  const { t } = useTranslation()
  if (!result) return null
  const key = result.kind === 'failed' && result.status === 413 ? 'size' : result.kind
  return <span className="block text-xs font-medium">{t(`gpx.save.${key}`)}</span>
}

export function GpxImportActions({ controls, selection, onEditInPlanner }: Props) {
  const { t } = useTranslation()
  const editHintId = useId()
  const { data: capabilities } = useCapabilities()
  const [lines, setLines] = useState<GpxLine[]>([])
  const [editLine, setEditLine] = useState<GpxLine | null>(null)

  const all = selection.selected.size === selection.preview.lines.length
  const singleLine = singleSelectedLine(selection)
  const plannerAvailable = featureAvailable(capabilities, 'routing')
  const plannerMissing = featureMissing(capabilities, 'routing')
  const busy = controls.reading || controls.saves.pendingId !== null
  // Either planner entry point can discard the entire preview, including unselected retries.
  const unresolved = Array.from(controls.saves.results.values()).some(result => result.kind === 'uncertain')
  const canEdit = !busy && !unresolved && plannerAvailable

  const editHint = (() => {
    if (!onEditInPlanner) return null
    if (unresolved) return t('gpx.save.uncertain')
    if (plannerMissing) {
      return t('map.plannerUnavailableTooltip')
    }
    if (selection.selected.size > 1) return t('gpx.edit.singleRequired')
    return null
  })()

  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        {selection.preview.lines.length > 1 && (
          <button type="button" className={link} onClick={() => controls.change({ kind: 'all', selected: !all })}>
            {t(all ? 'sportFilter.deselectAll' : 'sportFilter.selectAll')}
          </button>
        )}
        <div className="ml-auto flex flex-wrap items-center gap-2">
          {onEditInPlanner && (
            <button
              type="button"
              className={secondary}
              disabled={!singleLine || !canEdit}
              aria-describedby={editHint ? editHintId : undefined}
              onClick={() => singleLine && setEditLine(singleLine)}
            >
              {t('gpx.edit.action')}
            </button>
          )}
          <button
            type="button"
            className={primary}
            disabled={controls.reading || !selection.selected.size}
            onClick={() => setLines(selectedLines(selection))}
          >
            {t('gpx.save.review')}
          </button>
        </div>
      </div>
      {editHint && (
        <p id={editHintId} className="text-xs text-neutral-600 dark:text-neutral-400">
          {editHint}
        </p>
      )}
      {lines.length > 0 &&
        createPortal(
          <Review controls={controls} selection={selection} lines={lines} dismiss={() => setLines([])} />,
          document.body,
        )}
      {editLine &&
        !unresolved &&
        onEditInPlanner &&
        createPortal(
          <EditReview
            controls={controls}
            selection={selection}
            line={editLine}
            plannerAvailable={plannerAvailable}
            dismiss={() => setEditLine(null)}
            onConfirm={onEditInPlanner}
          />,
          document.body,
        )}
    </div>
  )
}

function EditReview({
  controls,
  selection,
  line,
  plannerAvailable,
  dismiss,
  onConfirm,
}: {
  controls: GpxControls
  selection: GpxSelection
  line: GpxLine
  plannerAvailable: boolean
  dismiss: () => void
  onConfirm: (draft: PlannedRoute, selection: GpxSelection) => void
}) {
  const { t } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const title = useId()
  const [values, setValues] = useState<GpxDetails>(
    () =>
      selection.details.get(line.id) ??
      suggestGpxMetadata(line, selection.preview.metadataName, number => t('gpx.save.fallback', { number })),
  )
  const [invalid, setInvalid] = useState<string | null>(null)

  const error = gpxMetadataError(values)
  const update = (patch: Partial<GpxDetails>) => {
    setInvalid(null)
    if (!complete(controls.saves.results.get(line.id))) controls.saves.revise([line.id])
    setValues(old => ({ ...old, ...patch }))
  }

  function close() {
    controls.change({ kind: 'details', values: new Map([[line.id, values]]) })
    dismiss()
  }

  function submit() {
    if (!plannerAvailable) {
      setInvalid('unavailable')
      return
    }
    const built = buildGpxRoute(line, values)
    if ('error' in built) {
      setInvalid(built.error)
      return
    }
    const detailPatch = new Map([[line.id, values]])
    const updatedSelection = changeChoice(selection, { kind: 'details', values: detailPatch })
    controls.change({ kind: 'details', values: detailPatch })
    dismiss()
    onConfirm(built.draft, updatedSelection)
  }

  const omittedCourses = selection.preview.lines.length - 1
  const omittedWaypoints = selection.preview.waypoints.length
  const visible = selection.visible.has(line.id)

  return (
    <ModalShell onClose={close} ariaLabelledBy={title} className="mx-2 flex max-h-[92dvh] w-full flex-col gap-3 p-4">
      <ModalHeader titleId={title} onClose={close}>
        {t('gpx.edit.title')}
      </ModalHeader>
      <div className="min-h-0 space-y-3 overflow-y-auto overscroll-contain text-sm">
        <p className="text-xs text-neutral-600 dark:text-neutral-400">
          {t('gpx.course', { number: line.id + 1 })} · {formatDistance(line.distanceM)}{' '}
          {!visible && t('gpx.save.hidden')}
        </p>
        <p>{omittedCourses > 0 ? t('gpx.edit.scopeOmitted', { count: omittedCourses }) : t('gpx.edit.scopeSingle')}</p>
        {omittedWaypoints > 0 && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">
            {t('gpx.edit.omittedWaypoints', { count: omittedWaypoints })}
          </p>
        )}
        <div className="space-y-2">
          <RouteNameField value={values.name} onChange={name => update({ name })} autoFocus />
          <RouteSportField value={values} onChange={update} />
          <RouteElectricField value={values.is_electric} onChange={is_electric => update({ is_electric })} />
        </div>
        {(error || invalid) && (
          <p role="alert" className="text-xs text-red-700 dark:text-red-300">
            {invalid === 'unavailable'
              ? t('gpx.error.plannerUnavailable')
              : t(`gpx.save.${error ?? (invalid === 'name' || invalid === 'sport' ? invalid : 'invalid')}`)}
          </p>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-end gap-3">
        <button type="button" className={link} onClick={close}>
          {t('common.back')}
        </button>
        <button type="button" className={primary} onClick={submit} disabled={!plannerAvailable || error !== null}>
          {t('gpx.edit.confirm')}
        </button>
      </div>
    </ModalShell>
  )
}

interface Row {
  line: GpxLine
  values: GpxDetails
  result?: GpxSaveResult
}

function editable(row: Row) {
  return !complete(row.result) && row.result?.kind !== 'uncertain'
}

function Review({ controls, selection, lines, dismiss }: Props & { lines: GpxLine[]; dismiss: () => void }) {
  const { t } = useTranslation()
  const title = useId()
  const client = useQueryClient()
  const { change, saves } = controls
  const busy = saves.pendingId !== null
  // Keep typing local so it cannot redraw a large track on the map.
  const [details, setDetails] = useState(
    () =>
      new Map(
        lines.map(line => [
          line.id,
          selection.details.get(line.id) ??
            suggestGpxMetadata(line, selection.preview.metadataName, number => t('gpx.save.fallback', { number })),
        ]),
      ),
  )
  const rows = lines.map(line => ({
    line,
    values: details.get(line.id)!,
    result: saves.results.get(line.id),
  }))
  const fresh = rows.filter(row => !row.result)
  const available = rows.filter(editable)
  const shared = available[0]?.values
  const uniform =
    shared &&
    available.every(({ values }) => values.sport_type === shared.sport_type && values.sub_type === shared.sub_type)
  const [editing, setEditing] = useState(lines[0].id)
  const [invalid, setInvalid] = useState<number | null>(null)
  function update(targets: Row[], patch: Partial<GpxDetails>) {
    const values = new Map(targets.filter(editable).map(row => [row.line.id, { ...row.values, ...patch }]))
    saves.revise(values.keys())
    setDetails(old => new Map([...old, ...values]))
  }
  async function finish(operation: ReturnType<typeof saves.save>) {
    const results = await operation
    const ids = Array.from(results)
      .filter(([, result]) => complete(result))
      .map(([id]) => id)
    if (ids.length) {
      change({ kind: 'saved', ids })
      void client.invalidateQueries({ queryKey: ['routes'] })
    }
  }
  function submit(targets: Row[], copy = false) {
    const entries: GpxSaveEntry[] = []
    for (const { line, values } of targets) {
      const built = buildGpxRoute(line, values)
      if ('error' in built) {
        setInvalid(line.id)
        return
      }
      entries.push({ id: line.id, route: built.route })
    }
    void finish(copy ? saves.saveCopy(entries[0]) : saves.save(entries))
  }
  function close() {
    if (busy) saves.cancel()
    else {
      change({ kind: 'details', values: details })
      dismiss()
    }
  }
  const omitted = selection.preview.lines.length - lines.length
  return (
    <ModalShell onClose={close} ariaLabelledBy={title} className="mx-2 flex max-h-[92dvh] w-full flex-col gap-3 p-4">
      <ModalHeader titleId={title} onClose={close}>
        {t('gpx.save.review')}
      </ModalHeader>
      <div className="min-h-0 space-y-3 overflow-y-auto overscroll-contain text-sm">
        <p>{t('gpx.save.scope', { count: lines.length, omitted })}</p>
        {available.length > 1 && (
          <RouteSportField
            label={t('gpx.save.shared')}
            disabled={busy}
            value={uniform ? shared : { sport_type: OPEN_SPORT_TYPE, sub_type: '' }}
            onChange={sport => update(rows, sport)}
          />
        )}
        <ol className="divide-y divide-neutral-200 dark:divide-neutral-700">
          {rows.map(row => {
            const { id } = row.line
            return (
              <ReviewRow
                key={id}
                row={row}
                open={editing === id}
                busy={busy}
                pending={saves.pendingId === id}
                visible={selection.visible.has(id)}
                invalid={invalid === id}
                edit={() => setEditing(id)}
                update={patch => update([row], patch)}
                copy={() => submit([row], true)}
                retry={() => void finish(saves.retry(id))}
              />
            )
          })}
        </ol>
      </div>
      <div className="flex flex-wrap items-center justify-end gap-3">
        <button type="button" className={link} onClick={close}>
          {t(busy ? 'common.cancel' : 'common.back')}
        </button>
        {fresh.length > 0 && (
          <button
            type="button"
            className={primary}
            onClick={() => submit(fresh)}
            disabled={busy || fresh.some(row => gpxMetadataError(row.values) !== null)}
          >
            {t('gpx.save.confirm', { count: fresh.length })}
          </button>
        )}
      </div>
    </ModalShell>
  )
}

interface RowProps {
  row: Row
  open: boolean
  busy: boolean
  pending: boolean
  visible: boolean
  invalid: boolean
  edit: () => void
  update: (patch: Partial<GpxDetails>) => void
  copy: () => void
  retry: () => void
}

// A new planner draft can have different metadata from the saved course.
function displayedDetails({ result, values }: Row): GpxDetails {
  if (!complete(result)) return values
  const { name, sport_type, sub_type, is_electric } = result.route
  return { name, sport_type, sub_type: sub_type ?? '', is_electric: is_electric ?? false }
}

function ReviewRow({ row, open, busy, pending, visible, invalid, edit, update, copy, retry }: RowProps) {
  const { t, i18n } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const { line, result } = row
  const values = displayedDetails(row)
  const editing = open && editable(row)
  const error = gpxMetadataError(values)
  return (
    <li className="space-y-2 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-2">
        <span className="text-xs">
          {t('gpx.course', { number: line.id + 1 })} · {formatDistance(line.distanceM)}{' '}
          {!visible && t('gpx.save.hidden')}
        </span>
        {!editing && editable(row) && (
          <button className={link} type="button" disabled={busy} onClick={edit}>
            <Pencil size={14} className="mr-1 inline" aria-hidden />
            {t('gpx.save.edit')}
          </button>
        )}
      </div>
      {editing ? (
        <div className="space-y-2">
          <RouteNameField value={values.name} onChange={name => update({ name })} disabled={busy} />
          <RouteSportField value={values} onChange={update} disabled={busy} />
          <RouteElectricField
            value={values.is_electric}
            onChange={is_electric => update({ is_electric })}
            disabled={busy}
          />
        </div>
      ) : (
        <div className="[overflow-wrap:anywhere]">
          <bdi className="block font-medium">{values.name}</bdi>
          {error !== 'sport' &&
            sportDetailLabel(values.sport_type, values.sub_type, supportedLanguageFrom(i18n.language))}
          {values.is_electric && <> · {t('routePlanner.metadata.eDrive')}</>}
        </div>
      )}
      {(error || invalid) && (
        <p className="text-xs text-red-700 dark:text-red-300">{t(`gpx.save.${error ?? 'invalid'}`)}</p>
      )}
      <div role="status">{pending ? t('common.saving') : <GpxResultLabel result={result} />}</div>
      {result?.kind === 'duplicate' && (
        <button className={link} type="button" disabled={busy} onClick={copy}>
          {t('gpx.save.copy')}
        </button>
      )}
      {(result?.kind === 'uncertain' || result?.kind === 'failed') && (
        <button className={link} type="button" disabled={busy} onClick={retry}>
          {t('common.retry')}
        </button>
      )}
    </li>
  )
}
