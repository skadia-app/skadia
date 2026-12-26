import { useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import type { Gear, GearStatus } from '@/api/types'
import {
  type WorkshopDirectSpan,
  type WorkshopResult,
  type WorkshopRow,
  type WorkshopTarget,
  type WorkshopView,
} from '@/api/workshop'
import type { GearFormDraft } from '@/components/GearForm'
import type { GearCategoryScope } from '@/lib/gearSchemaTypes'
import { useGearSchema } from '@/lib/gearSchema'
import { useOptionalToast } from '@/lib/toast'
import { ApplyTemplate } from './apply/ApplyTemplate'
import { startCapture } from './catalog/drafts'
import type { Template } from './catalog/model'
import { useCatalogAddition } from './catalog/useCatalogAddition'
import { ChangeTime, type ChangeTimeValue } from './ChangeTime'
import { resolveChangeTime, type ChangeTimeContext } from './changeTimeValue'
import { changeLocalFields } from './dates'
import { EquipmentEditor } from './equipment/EquipmentEditor'
import type { EquipmentEditorProps, EquipmentFollowUp, EquipmentIntent } from './equipment/equipmentTypes'
import type { RetroactiveContext } from './history/types'
import { EditorDialog } from './maintenance/Maintenance'
import { mutedClass, secondaryClass } from './controls'
import { CareCost } from './maintenance/CareCost'
import type { CareCostContext, CareEditor, MaintenanceProps } from './maintenance/types'
import { AttachPart } from './editor/AttachPart'
import { parentKey } from './editor/catalog'
import { PartEditorHost } from './editor/PartEditorHost'
import { WorkshopDialog } from './WorkshopDialog'
import { isPartIntent, retroactiveIntents, type PartEditorContext, type PartEditorIntent } from './editor/plan'
import { type WorkshopPartChange, type WorkshopPartIntent } from './partPresentation'
import { usePartActionLabel } from './usePartActionLabel'
import { useRecords } from './useRecords'
import { InventoryAt, inventoryQuery, type DatedInventory } from './InventoryAt'
import { oldestRevision, type DraftBase } from './rebase'
import { lookup, mountedOn, targetKey, uniqueRows } from './rows'
import { MountingEditor, useMountingTitle } from './review/MountingEditor'
import { StartEditor } from './review/StartEditor'
import { useConfirmation } from './WorkshopConfirmation'
import type { useWorkshopLinks } from './workshopLinks'
import { LoadFailed, ReadState } from './readState'

type Original = NonNullable<ChangeTimeContext['original']>

type Editor =
  | {
      kind: 'part'
      intent: PartEditorIntent
      row?: WorkshopRow
      time: ChangeTimeValue
      original?: Original
      initialTypeKey?: string
      initialSlot?: string
      initialParent?: string
      initialReplacement?: string
      /** What it was opened as when that differs from the intent, e.g. detaching a part is a move to storage. */
      title?: WorkshopPartIntent
      /** The editor went on to the other way of dealing with a fill or set. */
      mode?: 'swap' | 'work'
    }
  | { kind: 'attach'; assembly: WorkshopRow }
  | {
      kind: 'equipment'
      intent: EquipmentIntent
      status?: GearStatus
      draft?: GearFormDraft
      time: ChangeTimeValue
      original?: Original
    }
  | { kind: 'care'; editor: CareEditor; row?: WorkshopRow }
  | {
      kind: 'template'
      template: Template
      time: ChangeTimeValue
      /** Equipment that was just created and gets its parts from the template. */
      created?: WorkshopTarget
    }
  | {
      kind: 'retroactive'
      target?: WorkshopTarget
      time: ChangeTimeValue
      /** The time it opened with; a mounting starts only at one the user chose. */
      preset: ChangeTimeValue
      /** The instant of the entry or view it was opened from. */
      original?: Original
      recorded?: WorkshopDirectSpan
    }
  | { kind: 'mounting'; row: WorkshopRow; gearId?: string; recorded?: WorkshopDirectSpan; at?: string }
  | { kind: 'start'; row: WorkshopRow }

export interface WorkshopEditorsInput {
  /** The view whose revision and zone the confirmation starts from. */
  view: WorkshopView
  /** The legacy gear record, used by the equipment editor's metadata form. */
  gear?: Gear
  /** The equipment row of the page, with its identity. */
  gearRow?: WorkshopRow
  /** Parts of the page, used for names in previews and as care targets. */
  rows: readonly WorkshopRow[]
  links: ReturnType<typeof useWorkshopLinks>
  categoryScope?: GearCategoryScope
  /** The instant a historical selection shows; past entries start there. */
  asOf?: string
  /** Load the complete account inventory, e.g. while a rotation needs spare parts. */
  inventoryNeeded?: boolean
  renderCostFields?: (context: CareCostContext) => ReactNode
  /** Entries of the original equipment form; its editor opens with them. */
  draft?: GearFormDraft
}

/** What an open editor works on: the entries as they were when it opened. */
interface EditorBase extends DraftBase {
  gear?: Gear
  gearRow?: WorkshopRow
  inventory: readonly WorkshopRow[]
}

/** The state a change was built from: what the editor opened with, or the records of the earlier time chosen in it. */
function builtFrom(base: EditorBase, { past, rows }: DatedInventory, now?: string): DraftBase {
  if (!past) return { ...base, now }
  return { ...base, revision: oldestRevision(base.revision, past.revision), rows, asOf: past.at }
}

const retroactiveEquipmentIntents: EquipmentIntent[] = ['status', 'edit']

/**
 * One editor host per page: it owns which editor is open, the change time of
 * part and equipment editors and the confirmation of every workshop change.
 */
export function useWorkshopEditors({
  view,
  gear,
  gearRow,
  rows,
  links,
  categoryScope,
  asOf,
  inventoryNeeded = false,
  renderCostFields,
  draft,
}: WorkshopEditorsInput) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  const actionLabel = usePartActionLabel()
  const mountingTitle = useMountingTitle()
  const toast = useOptionalToast()
  const [editor, setEditor] = useState<Editor | undefined>(
    draft && { kind: 'equipment', intent: gear ? 'edit' : 'create', draft, time: { mode: 'now' } },
  )
  // Editors need the frozen definitions (templates, slots, fields) of every
  // possible parent and replacement; the server sends them only on request.
  const inventory = useRecords(inventoryQuery, inventoryNeeded || !!editor, true)
  const inventoryRows = inventory.view?.items ?? []
  const equipment = inventoryRows.filter(row => row.target.kind === 'gear')
  const parts = inventoryRows.filter(row => row.target.kind === 'part')
  const all = uniqueRows(gearRow && [gearRow], rows, inventoryRows)
  // The entry's own target is always among the rows, even where the page lists
  // none of its own, as in the parts stock.
  const careTargetRow =
    editor?.kind === 'care' && editor.editor.target ? (lookup(all, editor.editor.target) ?? editor.row) : undefined
  const careRows = uniqueRows(gearRow && [gearRow], rows, careTargetRow && [careTargetRow])
  const { start, confirmation } = useConfirmation(view, all, links.reviewLinks, inventory.view?.revision)
  const addToCatalog = useCatalogAddition(start)
  const zone = view.zone
  // What the user edits stays as it was when the editor opened, with its revision. Rows that arrive later belong to a
  // newer state; the confirmation applies the entries to that one.
  const [base, setBase] = useState<EditorBase>()
  const wanted = editor?.kind === 'template' ? editor.created : undefined
  const complete = !!inventory.view && !inventory.pending && !inventory.failed
  if (!base && editor?.kind === 'equipment')
    setBase({
      revision: view.revision,
      rows: gearRow ? [gearRow] : [],
      rotations: view.rotations,
      gear,
      gearRow,
      inventory: [],
    })
  else if (
    !base &&
    (editor?.kind === 'part' || editor?.kind === 'template') &&
    complete &&
    (!wanted || lookup(inventoryRows, wanted))
  )
    setBase({
      revision: oldestRevision(view.revision, inventory.view?.revision),
      rows: uniqueRows(editor.kind === 'part' && editor.row ? [editor.row] : undefined, all),
      rotations: view.rotations,
      gearRow,
      inventory: inventoryRows,
    })
  function show(next?: Editor) {
    setEditor(next)
    setBase(undefined)
  }
  const close = () => show()
  const now = (original?: Original): ChangeTimeValue => ({ mode: original ? 'original' : 'now' })

  const open: WorkshopPartChange = (intent, row, taskId, options) => {
    if (intent === 'service' || intent === 'interval') {
      const target = row?.target
      show({
        kind: 'care',
        editor: intent === 'service' ? { kind: 'event', target, taskId } : { kind: 'task', target },
        row,
      })
    } else if (intent === 'backdate') {
      const at = options?.at ?? asOf ?? view.asOf
      onRetroactive({ target: row?.target, at: at === view.now ? undefined : at })
    } else if (intent === 'detach') {
      // A part on a stored assembly leaves it for storage on its own.
      show({ kind: 'part', intent: 'store', row, time: now(), title: 'detach' })
    } else if (intent === 'mount') {
      // A free part goes to equipment or an assembly with the transfer editor.
      show({ kind: 'part', intent: 'transfer', row, time: now(), title: 'mount' })
    } else if (intent === 'position') {
      // A part without a position takes one where it is: a move to the same holder, other places stay open.
      if (row)
        show({
          kind: 'part',
          intent: 'transfer',
          row,
          time: now(),
          initialParent: parentKey({ ...row, at: row.today }),
          title: 'position',
        })
    } else if (intent === 'attach') {
      if (row) show({ kind: 'attach', assembly: row })
    } else if (isPartIntent(intent)) {
      show({ kind: 'part', intent, row, time: now(), initialTypeKey: options?.typeKey })
    }
  }

  function openEquipment(intent: EquipmentIntent, status?: GearStatus) {
    show({ kind: 'equipment', intent, status, time: now() })
  }

  function openNewPart(typeKey: string, slot?: string) {
    show({ kind: 'part', intent: 'create', time: now(), initialTypeKey: typeKey, initialSlot: slot })
  }

  /** Opens a maintenance or measurement editor, e.g. to edit one interval of a part. */
  function openCare(editor: CareEditor) {
    show({ kind: 'care', editor })
  }

  /** Records or corrects where a part was; `gearId` is the equipment the records name for it. */
  function openMounting(row: WorkshopRow, gearId?: string) {
    show({ kind: 'mounting', row, gearId })
  }

  /** Opens the common start of the page's equipment and its parts. */
  function openStart() {
    if (gearRow) show({ kind: 'start', row: gearRow })
  }

  function openTemplate(template: Template) {
    show({ kind: 'template', template, time: now() })
  }

  /** Goes on after new equipment was saved: to its page, unless a template comes first. */
  function equipmentCreated(target: WorkshopTarget, time: ChangeTimeValue, followUp?: EquipmentFollowUp) {
    const template =
      followUp?.kind === 'template' ? schema.templates?.find(item => item.key === followUp.key) : undefined
    if (template) {
      show({ kind: 'template', template, time, created: target })
      return
    }
    close()
    if (followUp?.kind === 'capture') {
      startCapture()
      links.navigate(links.url(undefined, { tab: 'templates' }))
    } else links.openTarget(target)
  }

  /** Shows what the template built: new equipment or a new assembly, otherwise what it was applied to. */
  function templateApplied(result: WorkshopResult, target?: WorkshopTarget) {
    close()
    const built = result.references?.templateRoot ?? target
    if (built) links.openTarget(built)
    toast?.addToast({ type: 'success', title: t('workshop.catalog.applied') })
  }

  /**
   * A swap takes the part it was opened on out of service: a detail panel showing that
   * part moves on to the replacement, or closes when the old part was only discarded.
   */
  function followSwap(context: PartEditorContext, result: WorkshopResult) {
    const old = context.source?.target.id
    if (context.intent !== 'swap' || !old || links.partId !== old) return
    const next = context.target.id ? context.target : result.references?.[context.target.localRef ?? '']
    links.edit({ component: next?.id && next.id !== old ? next.id : null })
  }

  function onRetroactive({ target, at, anchor, interval }: RetroactiveContext) {
    const today = changeLocalFields(zone, new Date(view.now))
    const preset: ChangeTimeValue = at
      ? { mode: 'original' }
      : { mode: 'date', date: today.date, time: today.time.slice(0, 5) }
    show({
      kind: 'retroactive',
      target,
      time: preset,
      preset,
      original: at ? { at, anchor } : undefined,
      recorded: interval?.recorded,
    })
  }

  function time(value: ChangeTimeValue, original: Original | undefined, update: (value: ChangeTimeValue) => void) {
    const context = { zone, original }
    const resolved = resolveChangeTime(value, context)
    return {
      context,
      resolved,
      /** What stands for "now" while the editor is open; the changes count from the moment they are sent. */
      now: value.mode === 'now' && resolved.ok ? resolved.at : undefined,
      /** The instant whose records count for the change; none for now, empty while the time is not valid. */
      recordsAt: value.mode === 'now' ? undefined : resolved.ok ? resolved.at : '',
      render: (inventory?: DatedInventory) => (
        <>
          <ChangeTime {...context} value={value} onChange={update} loading={inventory?.pending} />
          {inventory?.failed && <LoadFailed className="mt-2" onRetry={inventory.retry} />}
        </>
      ),
    }
  }

  function updateTime(value: ChangeTimeValue) {
    setEditor(current =>
      current &&
      (current.kind === 'part' ||
        current.kind === 'equipment' ||
        current.kind === 'template' ||
        current.kind === 'retroactive')
        ? { ...current, time: value }
        : current,
    )
  }

  const careProps: MaintenanceProps = {
    rows: careRows,
    zone,
    now: view.now,
    onReview: (changes, onCommitted) => start(changes, () => onCommitted()),
    // Work on equipment or a part can carry its cost, as from the maintenance plan.
    renderCostFields:
      renderCostFields ??
      (context => (
        <CareCost
          context={context}
          rows={careRows}
          gearId={gearRow?.target.kind === 'gear' ? gearRow.target.id : undefined}
        />
      )),
  }

  let dialog: ReactNode = null
  if (editor?.kind === 'care') {
    dialog = <EditorDialog editor={editor.editor} props={careProps} onClose={close} />
  } else if (editor?.kind === 'part') {
    const { resolved, now, recordsAt, render } = time(editor.time, editor.original, updateTime)
    const row = editor.row && (lookup(base?.inventory ?? inventoryRows, editor.row.target) ?? editor.row)
    dialog = (
      <WorkshopDialog
        title={actionLabel(
          editor.mode ?? editor.title ?? editor.intent,
          row,
          editor.mode ? undefined : editor.initialTypeKey,
        )}
        maxWidth="max-w-3xl"
        onClose={close}
      >
        {base ? (
          <InventoryAt today={base.inventory} at={recordsAt}>
            {dated => (
              <PartEditorHost
                key={[editor.intent, row?.target.id].join('/')}
                intent={editor.intent}
                row={row && (lookup(dated.rows, row.target) ?? row)}
                gearId={gearRow?.target.id}
                initialTypeKey={editor.initialTypeKey}
                initialSlot={editor.initialSlot}
                initialParent={editor.initialParent}
                initialReplacement={editor.initialReplacement}
                inventory={dated.parts}
                equipment={dated.equipment}
                at={resolved.ok ? resolved.at : ''}
                pastAt={recordsAt}
                renderTime={() => render(dated)}
                waiting={dated.pending || dated.failed}
                zone={zone}
                onCancel={close}
                onMode={mode => setEditor(current => (current?.kind === 'part' ? { ...current, mode } : current))}
                onSwap={(occupant, replacement) =>
                  setEditor({
                    kind: 'part',
                    intent: 'swap',
                    row: occupant,
                    time: editor.time,
                    original: editor.original,
                    initialReplacement: replacement?.target.id,
                  })
                }
                onReview={(changes, context, refused) =>
                  start(
                    changes,
                    result => {
                      close()
                      followSwap(context, result)
                    },
                    builtFrom(base, dated, now),
                    refused,
                  )
                }
                onCatalog={addToCatalog}
              />
            )}
          </InventoryAt>
        ) : (
          <EditorInventory inventory={inventory} waiting />
        )}
      </WorkshopDialog>
    )
  } else if (editor?.kind === 'attach') {
    const assembly = lookup(inventoryRows, editor.assembly.target) ?? editor.assembly
    dialog = (
      <WorkshopDialog key="attach" title={t('workshop.parts.actions.attach')} onClose={close}>
        <EditorInventory inventory={inventory}>
          <AttachPart
            assembly={assembly}
            equipment={equipment}
            inventory={parts}
            onCancel={close}
            onChoose={part =>
              show({
                kind: 'part',
                intent: 'transfer',
                row: part,
                time: now(),
                initialParent: targetKey(assembly.target),
              })
            }
          />
        </EditorInventory>
      </WorkshopDialog>
    )
  } else if (editor?.kind === 'template') {
    const { resolved, now, recordsAt, render } = time(editor.time, undefined, updateTime)
    const { created } = editor
    const target = created ? lookup(base?.rows ?? [], created) : base?.gearRow
    // Without the template the new equipment still opens.
    const cancel = () => (created ? equipmentCreated(created, editor.time) : close())
    dialog = (
      <WorkshopDialog title={t('workshop.catalog.apply')} maxWidth="max-w-3xl" onClose={cancel}>
        {base ? (
          <InventoryAt today={base.inventory} at={recordsAt}>
            {dated => (
              <ApplyTemplate
                template={editor.template}
                target={recordsAt === undefined ? target : (lookup(dated.rows, target?.target) ?? target)}
                fresh={!!created}
                equipment={dated.equipment}
                inventory={dated.parts}
                at={resolved.ok ? resolved.at : ''}
                zone={zone}
                renderTime={() => render(dated)}
                waiting={dated.pending || dated.failed}
                onCancel={cancel}
                onReview={(changes, applied) =>
                  start(changes, result => templateApplied(result, applied), builtFrom(base, dated, now))
                }
              />
            )}
          </InventoryAt>
        ) : (
          <EditorInventory inventory={inventory} waiting />
        )}
      </WorkshopDialog>
    )
  } else if (editor?.kind === 'equipment') {
    const { resolved, now, recordsAt, render } = time(editor.time, editor.original, updateTime)
    // Only retiring asks for the parts, those mounted at the time of the change.
    const status = editor.intent === 'status'
    const equipmentEditor = (mounted?: EquipmentEditorProps['mounted'], dated?: DatedInventory) =>
      base && (
        <EquipmentEditor
          intent={editor.intent}
          gear={base.gear}
          row={base.gearRow}
          categoryScope={categoryScope}
          status={editor.status}
          draft={editor.draft}
          at={resolved.ok ? resolved.at : undefined}
          anchor={resolved.ok ? resolved.anchor : undefined}
          beforeId={resolved.ok ? resolved.beforeId : undefined}
          zone={zone}
          equipment={equipment}
          mounted={mounted}
          renderTime={() => render(dated)}
          onReview={(changes, context) =>
            start(
              changes,
              result => {
                const created = context?.gearRef ? result.references?.[context.gearRef] : undefined
                if (created?.kind === 'gear') equipmentCreated(created, editor.time, context?.followUp)
                else close()
              },
              // The form shows the details of the page's time; only what was changed goes into those of the change's time.
              { ...base, now, asOf: recordsAt, rowsOfOtherTime: !!asOf || !!recordsAt },
            )
          }
          onClose={close}
        />
      )
    dialog =
      status && base ? (
        <InventoryAt today={inventoryRows} at={recordsAt}>
          {dated =>
            equipmentEditor(
              {
                parts: mountedOn(dated.parts, base.gear?.id ?? base.gearRow?.target.id ?? ''),
                pending: dated.pending || !complete,
              },
              dated,
            )
          }
        </InventoryAt>
      ) : (
        equipmentEditor()
      )
  } else if (editor?.kind === 'mounting' || editor?.kind === 'start') {
    const row = lookup(inventoryRows, editor.row.target) ?? editor.row
    // These editors bring their own dialog, so an incomplete inventory shows in a plain one.
    dialog =
      inventory.failed || inventory.pending || !inventory.view ? (
        <WorkshopDialog
          title={
            editor.kind === 'start'
              ? t('workshop.review.start.title', { name: row.name })
              : mountingTitle(row, editor.recorded)
          }
          onClose={close}
        >
          <EditorInventory inventory={inventory} />
        </WorkshopDialog>
      ) : editor.kind === 'start' ? (
        <StartEditor gear={row} zone={zone} inventory={inventoryRows} onClose={close} onReview={start} />
      ) : (
        <MountingEditor
          row={row}
          gearId={editor.gearId}
          recorded={editor.recorded}
          initialAt={editor.at}
          zone={zone}
          inventory={inventoryRows}
          onClose={close}
          onReview={start}
        />
      )
  } else if (editor?.kind === 'retroactive') {
    const { resolved, render } = time(editor.time, editor.original, updateTime)
    // The chosen instant goes on to the editor that records the entry.
    const original = resolved.ok ? { at: resolved.at, anchor: resolved.anchor } : undefined
    const chosen = !!original?.anchor || editor.time !== editor.preset
    const targetRow = editor.target && lookup(all, editor.target)
    const equipment = !editor.target || editor.target.kind === 'gear'
    const careTarget = editor.target ?? gearRow?.target
    const careRow = careTarget && lookup(all, careTarget)
    dialog = (
      <WorkshopDialog title={t('workshop.history.actions.retroactive')} onClose={close}>
        {targetRow && <p className={mutedClass}>{targetRow.name}</p>}
        {render()}
        <p className="text-sm">{t('workshop.detail.retroactive.choose')}</p>
        <div className="flex flex-wrap gap-2">
          {equipment && careRow?.target.kind === 'gear' && (
            <button type="button" className={secondaryClass} onClick={() => show({ kind: 'start', row: careRow })}>
              {t('workshop.review.start.action')}
            </button>
          )}
          {!equipment && targetRow && (
            <>
              {editor.recorded && (
                <button
                  type="button"
                  className={secondaryClass}
                  onClick={() => show({ kind: 'mounting', row: targetRow, recorded: editor.recorded })}
                >
                  {t('workshop.review.mounting.correct')}
                </button>
              )}
              <button
                type="button"
                className={secondaryClass}
                disabled={!original}
                onClick={() =>
                  show({
                    kind: 'mounting',
                    row: targetRow,
                    gearId: targetRow.today.presumedGearId ?? gearRow?.target.id,
                    at: chosen ? original?.at : undefined,
                  })
                }
              >
                {t('workshop.review.mounting.add')}
              </button>
            </>
          )}
          {equipment
            ? retroactiveEquipmentIntents.map(intent => (
                <button
                  key={intent}
                  type="button"
                  className={secondaryClass}
                  disabled={!original}
                  onClick={() => show({ kind: 'equipment', intent, time: now(original), original })}
                >
                  {t(intent === 'status' ? 'gearPages.statusActions.change' : 'gearPages.actions.edit')}
                </button>
              ))
            : targetRow &&
              retroactiveIntents(schema, targetRow).map(intent => (
                <button
                  key={intent}
                  type="button"
                  className={secondaryClass}
                  disabled={!original}
                  onClick={() => show({ kind: 'part', intent, row: targetRow, time: now(original), original })}
                >
                  {actionLabel(intent, targetRow)}
                </button>
              ))}
          <button
            type="button"
            className={secondaryClass}
            disabled={!careRow || !original}
            onClick={() =>
              show({ kind: 'care', editor: { kind: 'event', target: careRow?.target, presetTime: original } })
            }
          >
            {t('workshop.care.actions.addWork')}
          </button>
        </div>
        {!equipment && !targetRow && <EditorInventory inventory={inventory} />}
        <div className="flex justify-end">
          <button type="button" className={secondaryClass} onClick={close}>
            {t('common.cancel')}
          </button>
        </div>
      </WorkshopDialog>
    )
  }

  return {
    open,
    openEquipment,
    openNewPart,
    openCare,
    openMounting,
    openStart,
    openTemplate,
    onRetroactive,
    start,
    inventory: inventoryRows,
    inventoryPending: inventory.pending,
    retryInventory: inventory.failed ? inventory.retry : undefined,
    // Editors open from places that are dialogs themselves, e.g. the part
    // detail sheet on narrow screens, which lives at the end of the body.
    // Dialogs of equal depth stack in document order, so an editor gets a
    // portal of its own: it is appended after the dialog that opened it and
    // covers it. The confirmation brings its own portal.
    element: (
      <>
        {dialog && createPortal(dialog, document.body)}
        {confirmation}
      </>
    ),
  }
}

/** Shows an editor once the complete inventory it chooses from is loaded, and how to load it again when that failed. */
function EditorInventory({
  inventory,
  waiting,
  children,
}: {
  inventory: ReturnType<typeof useRecords>
  /** The loaded inventory does not contain just created equipment yet. */
  waiting?: boolean
  children?: ReactNode
}) {
  if (inventory.failed || inventory.pending || !inventory.view || waiting)
    return <ReadState pending failed={inventory.failed} onRetry={inventory.retry} />
  return children
}
