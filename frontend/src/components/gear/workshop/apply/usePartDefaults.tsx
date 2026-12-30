import { deepEqual } from '@/lib/deepEqual'
import { withExplicitRemoteFunctions } from '../editor/remoteValues'
import { useState, useRef } from 'react'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useGearSchema } from '@/lib/gearSchema'
import type {
  WorkshopChange,
  WorkshopMove,
  WorkshopAssemblyAction,
  WorkshopIdentityInput,
  WorkshopOperation,
  WorkshopRow,
  ServiceTask,
} from '@/api/workshop'
import { compareChangeInstants } from '../changeTimeValue'
import type { PartEditorContext } from '../PartEditor'
import { metadata, parentKey, replacementSlot, takesOverIntervals } from '../editor/catalog'
import { Choice } from '../editor/fields'
import { mutedClass } from '../controls'
import { TaskConditions } from '../maintenance/CareLists'
import { useLabels } from '../catalog/controls'
import { transfer, transferUnasked, type TransferResult } from './transfer'
import { Transfers } from './Transfers'
import { type Decisions } from './types'
import { targetKey } from '../rows'

export interface DefaultsOptions {
  equipment: readonly WorkshopRow[]
  inventory: readonly WorkshopRow[]
  zone: string
  operations?: readonly WorkshopOperation[]
}
type Editor = PartEditorContext & {
  parent?: WorkshopRow
  slotKey?: string
  originalIdentity?: WorkshopIdentityInput
  copiedFields?: readonly string[]
}
interface Extras {
  key: string
  decisions?: Decisions
  taskIds?: string[]
}

function amend(changes: WorkshopChange[], result: TransferResult): WorkshopChange[] | null {
  if (result.blocked) return null
  const { input, attributes } = result
  const { target, existing, at } = input
  const updated = { ...input.identity, attributes }
  const index = changes.findIndex(
    change =>
      (change.kind === 'edit' || change.kind === 'create') &&
      change.target.kind === target.kind &&
      change.target.id === target.id &&
      change.target.localRef === target.localRef,
  )
  const amended = changes.map(change => {
    if (!result.remoteFunctions || change.kind !== 'move' || !Array.isArray(change.data.moves)) return change
    const moves = change.data.moves.map((move: WorkshopMove) =>
      move.partId === target.id && (move.parentId || move.gearId) && move.remoteFunctions === undefined
        ? { ...move, remoteFunctions: result.remoteFunctions }
        : move,
    )
    return { ...change, data: { ...change.data, moves } }
  })
  if (existing && deepEqual(attributes, withExplicitRemoteFunctions(metadata(existing).attributes ?? {}))) {
    // The part editor may already have scheduled an edit for checked fields.
    // A final decision to keep the target must not rewrite its snapshot.
    if (index >= 0 && changes[index].kind === 'edit') amended.splice(index, 1)
  } else if (index >= 0) {
    const original = changes[index]
    amended[index] = {
      ...original,
      data: {
        ...original.data,
        identity: updated,
        ...(original.kind === 'create' ? { skipAttributeDefaults: true } : {}),
      },
    }
  } else if (existing) {
    if (!existing.identity) return null
    amended.unshift({ kind: 'edit', target, at, data: { identity: updated } })
  }
  return [...amended, ...result.changes]
}

function eligible(row: WorkshopRow | undefined, at: string) {
  return (
    row?.care?.definitions?.filter(
      t =>
        !t.invalidDefinition &&
        compareChangeInstants(t.start, at) <= 0 &&
        (!t.oneOff || row.care?.tasks?.find(v => v.id === t.id)?.state !== 'completed'),
    ) ?? []
  )
}
function attachTasks(changes: WorkshopChange[], tasks: ServiceTask[], selection: string[], partId: string) {
  const ids = tasks.filter(t => selection.includes(t.id)).map(t => t.id)
  if (!ids.length) return changes
  return changes.map(change => {
    if (change.kind !== 'work' || !Array.isArray(change.data.actions)) return change
    const actions = change.data.actions.map((action: WorkshopAssemblyAction) =>
      action.partId === partId ? { ...action, taskIds: ids } : action,
    )
    return { ...change, data: { ...change.data, actions } }
  })
}

// Keep these decisions in the owner of the editor. Returning from a preview
// must show the exact same choices, while selecting another part starts fresh.
export function usePartDefaults({ equipment, inventory, zone, operations }: DefaultsOptions) {
  const schema = useGearSchema()
  const revision = useAuthSessionRevision()
  const { t, language } = useLabels()
  const ref = useRef<HTMLDivElement>(null)
  const [extras, setExtras] = useState<Extras>({ key: '' })

  /** What a part is mounted on. */
  const holderOfPart = (part: WorkshopRow) =>
    [...equipment, ...inventory].find(p => targetKey(p.target) === parentKey(part))

  function prepare(context: Editor) {
    const { intent, source, target, at, identity, originalIdentity, copyIntervals, isNew, typeKey } = context
    const existing: WorkshopRow | undefined = inventory.find(p => p.target.id === target.id)
    const parent: WorkshopRow | undefined = context.parent ?? (source ? holderOfPart(source) : undefined)
    const parentTemplate = parent?.identity?.definition.template
    const slot = context.slotKey
      ? parentTemplate?.slots?.find(s => s.key === context.slotKey)
      : replacementSlot(schema, parent, source, isNew || !existing ? { typeKey } : existing).next
    const template = schema.templates?.find(v => v.key === (identity?.templateKey ?? existing?.identity?.templateKey))
    // What else is taken from the old part only adds or removes choices; those already made stay.
    const key = JSON.stringify([
      revision,
      intent,
      source?.target.id,
      typeKey,
      target,
      parent?.target,
      slot?.key,
      template?.key,
    ])
    const state = key === extras.key ? extras : { key }
    const tasks = eligible(source, at)
    const decisions = { ...state.decisions, sourceFields: context.copiedFields?.slice() }
    if (!typeKey || (intent !== 'create' && intent !== 'swap') || (!isNew && target.id === source?.target.id))
      return { state, tasks, decisions }
    const original = existing ? metadata(existing) : (originalIdentity ?? identity)
    if (!original) return { state, tasks, decisions }
    const incoming = { ...(identity ?? original), attributes: { ...original.attributes } }
    const result = transfer(
      {
        schema,
        target,
        existing,
        mounting: intent === 'swap',
        identity: incoming,
        source,
        slot,
        template,
        slotTemplate: parentTemplate,
        at,
        zone,
        language,
        copyIntervals,
        operations,
      },
      decisions,
    )
    return { state, tasks, decisions, result }
  }
  function renderExtras(context: Editor) {
    const { state, tasks, result, decisions } = prepare(context)
    if (context.intent === 'work' && tasks.length)
      return (
        <fieldset className="min-w-0">
          <legend className="font-medium">{t('workshop.apply.performed')}</legend>
          <p className={mutedClass}>{t('workshop.apply.workHelp')}</p>
          <ul className="space-y-3">
            {tasks.map(task => {
              const restarts = state.taskIds?.includes(task.id) ?? false
              const status = context.source?.care?.tasks?.find(item => item.id === task.id)
              return (
                <li key={task.id}>
                  <Choice
                    checked={restarts}
                    onChange={checked =>
                      setExtras({
                        ...state,
                        taskIds: checked
                          ? [...(state.taskIds ?? []), task.id]
                          : state.taskIds?.filter(id => id !== task.id),
                      })
                    }
                  >
                    {task.name}
                  </Choice>
                  <div className="ms-6 space-y-1">
                    {status && <TaskConditions status={status} />}
                    <p className={mutedClass}>
                      {t(
                        !restarts
                          ? 'workshop.apply.continues'
                          : task.oneOff
                            ? 'workshop.apply.completes'
                            : 'workshop.apply.restarts',
                      )}
                    </p>
                  </div>
                </li>
              )
            })}
          </ul>
        </fieldset>
      )
    if (!result) return null
    if (result.input.existing && !result.input.existing.identity)
      return <p role="alert">{t('workshop.editor.errors.history')}</p>
    return (
      <div ref={ref} className="min-w-0">
        <Transfers
          integrated
          result={result}
          value={decisions}
          onChange={decisions => setExtras({ ...state, decisions })}
        />
      </div>
    )
  }
  /** Intervals and measurements of fills renewed along with their assembly, as when a fill is renewed on its own. */
  function fillIntervals(changes: readonly WorkshopChange[], { target, at }: Editor) {
    const actions = changes.flatMap(({ data }): WorkshopAssemblyAction[] =>
      Array.isArray(data.actions) ? data.actions : [],
    )
    return actions.flatMap(({ kind, partId, replacementPartId: localRef }) => {
      if (kind !== 'renewFill' || !localRef || localRef === target.localRef || localRef === target.id) return []
      const source = inventory.find(row => row.target.id === partId)
      const created = changes.find(change => change.kind === 'create' && change.target.localRef === localRef)
      const identity = created?.data.identity as WorkshopIdentityInput | undefined
      if (!source || !created || !identity) return []
      const copyIntervals = takesOverIntervals(schema, source, identity.typeKey)
      const slot = replacementSlot(schema, holderOfPart(source), source, { typeKey: identity.typeKey }).next
      return transferUnasked({
        schema,
        target: created.target,
        identity,
        source,
        slot,
        at,
        zone,
        language,
        copyIntervals,
        operations,
      }).changes
    })
  }
  function applyDefaults(planned: WorkshopChange[], context: Editor) {
    const changes = [...planned, ...fillIntervals(planned, context)]
    const { state, tasks, result } = prepare(context)
    if (context.intent === 'work' && context.source && state.taskIds)
      return attachTasks(changes, tasks, state.taskIds, context.source.target.id)
    if (!result) return changes
    if (result.input.existing && !result.input.existing.identity) return null
    if (result.blocked) {
      ref.current?.querySelector<HTMLElement>('[role="alert"]')?.focus()
      return null
    }
    return amend(changes, result)
  }
  return { renderExtras, applyDefaults }
}
