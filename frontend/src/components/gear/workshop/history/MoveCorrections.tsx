import { useEffect, useEffectEvent } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopMove, WorkshopOperation, WorkshopRow } from '@/api/workshop'
import { useGearSchema, type EffectiveGearSchema } from '@/lib/gearSchema'
import { definitionOf, layoutOf } from '../editor/catalog'
import { Destination } from '../editor/Destination'
import { placePart, placeProblem, type Placement } from '../editor/placement'
import { InventoryAt, inventoryQuery } from '../InventoryAt'
import { ReadState } from '../readState'
import { holderOf, lookup, targetKey } from '../rows'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { bikeMountPositionLabel } from '../partPresentation'
import { useRecords } from '../useRecords'
import { documentsSide } from './historyEvents'
import { historyTargetName, type FactProps } from './HistoryFacts'

/** The text keys of what keeps corrected parts from their places, by part. */
export type MoveProblems = Record<string, string | undefined>

interface Props extends Pick<FactProps, 'rows' | 'targetLabel'> {
  operation: WorkshopOperation
  /** The moves as corrected so far; a part that is missing was taken out of the operation. */
  moves: readonly WorkshopMove[]
  /** The time of the correction, empty while it is not valid. */
  at: string
  /** The problems the correction knows so far. */
  problems?: MoveProblems
  onChange: (moves: WorkshopMove[]) => void
  onProblems: (problems: MoveProblems) => void
}

/** Corrects where an operation put its parts, from the places and positions a transfer offers at that time. */
export function MoveCorrections(props: Props) {
  const today = useRecords(inventoryQuery, true, true)
  if (!today.view || today.pending || today.failed)
    return <ReadState pending failed={today.failed} onRetry={today.retry} />
  return (
    <InventoryAt today={today.view.items} at={props.at}>
      {({ rows }) => <MoveFields {...props} inventory={rows} />}
    </InventoryAt>
  )
}

/** Where every part is with the corrected moves. A part taken out holds nothing here; the server finds its place. */
function withMoves(rows: readonly WorkshopRow[], recorded: readonly WorkshopMove[], moves: readonly WorkshopMove[]) {
  const ids = new Set(recorded.map(move => move.partId))
  return rows.map(row => {
    if (row.target.kind !== 'part' || !ids.has(row.target.id)) return row
    const { gearId, parentId, slot, bikePosition, positionReason } =
      moves.find(move => move.partId === row.target.id) ?? {}
    const holder = parentId ? lookup(rows, { kind: 'part', id: parentId }) : undefined
    return {
      ...row,
      at: { ...row.at, gearId: gearId ?? holder?.at.gearId, parentId, slot, bikePosition, positionReason },
    }
  })
}

function samePlace(a: WorkshopMove, b: WorkshopMove) {
  return (
    a.partId === b.partId &&
    a.gearId === b.gearId &&
    a.parentId === b.parentId &&
    (a.slot ?? '') === (b.slot ?? '') &&
    (a.bikePosition ?? '') === (b.bikePosition ?? '')
  )
}

function placeMove(schema: EffectiveGearSchema, inventory: readonly WorkshopRow[], move: WorkshopMove) {
  const part = lookup(inventory, { kind: 'part', id: move.partId })
  if (!part) return undefined
  const holder = holderOf(move)
  return placePart(
    schema,
    {
      equipment: inventory.filter(row => row.target.kind === 'gear'),
      inventory: inventory.filter(row => row.target.kind === 'part'),
    },
    { parent: holder ? targetKey(holder) : '', slot: move.slot ?? '', bikePosition: move.bikePosition },
    { swap: false, primary: part, part },
  )
}

function correctedMove(
  schema: EffectiveGearSchema,
  inventory: readonly WorkshopRow[],
  original: WorkshopMove,
  key: string,
  slot: string,
  bikePosition?: string,
) {
  const [kind, id] = key.split(':')
  const next = {
    ...original,
    ...(!key && original.remoteFunctions && { remoteFunctions: undefined }),
    gearId: kind === 'gear' ? id : undefined,
    parentId: kind === 'part' ? id : undefined,
    slot: (key && slot) || undefined,
    bikePosition,
  }
  if (samePlace(next, original)) return original
  const bike = key ? placeMove(schema, inventory, next)?.bike : undefined
  const corrected = bike ? { ...next, slot: bike.slot?.key, bikePosition: bike.bikePosition } : next
  if (samePlace(corrected, original)) return original
  // Confirmation applies only to the recorded destination and side.
  const { positionReason: _reason, correctSide: _confirmed, crankStorage: _storage, ...changed } = corrected
  return changed
}

/** What keeps the corrected parts from their places at the time the inventory shows. */
function problemsOf(
  schema: EffectiveGearSchema,
  inventory: readonly WorkshopRow[],
  recorded: readonly WorkshopMove[],
  moves: readonly WorkshopMove[],
) {
  const placed = withMoves(inventory, recorded, moves)
  const problems: MoveProblems = {}
  for (const move of moves) {
    // What stands as recorded is not questioned.
    if (!holderOf(move) || recorded.some(item => samePlace(item, move))) continue
    const placement = placeMove(schema, placed, move)
    const { problem } = placement ? placeProblem(placement, { swap: false, fill: false }) : {}
    if (problem) problems[move.partId] = `workshop.editor.errors.${problem}`
  }
  return problems
}

/** The positions to choose from, with the recorded one even where the part does not fit. */
function positionsFor({ positions, parent }: Placement, slot: string | undefined) {
  if (!slot || !positions.length || positions.some(position => position.slot.key === slot)) return positions
  const recorded = parent && definitionOf(parent)?.template?.slots?.find(item => item.key === slot)
  return [...positions, { slot: recorded ?? { key: slot, componentType: '' } }]
}

function RecordedSidePlace({
  move,
  name,
  holder,
  schema,
}: {
  move?: WorkshopMove
  name?: string
  holder?: WorkshopRow
  schema: EffectiveGearSchema
}) {
  const { i18n } = useTranslation()
  if (!move) return null
  const template = holder && layoutOf(schema, holder)
  const position = bikeMountPositionLabel(move, template, supportedLanguageFrom(i18n.language), schema)
  return <p className="text-sm">{[name, position].filter(Boolean).join(' · ')}</p>
}

function MoveFields({
  operation,
  moves,
  rows,
  targetLabel,
  problems,
  onChange,
  onProblems,
  inventory,
}: Props & { inventory: readonly WorkshopRow[] }) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  const recorded = operation.data?.moves ?? []
  const placed = withMoves(inventory, recorded, moves)
  // The places also depend on the time, so they are judged again with every inventory read for it.
  const found = problemsOf(schema, inventory, recorded, moves)
  const outdated = recorded.some(({ partId }) => found[partId] !== problems?.[partId])
  const report = useEffectEvent(() => onProblems(found))
  useEffect(() => {
    if (outdated) report()
  }, [outdated, found])

  // Work that was done on a part, or with it, keeps the part in the operation.
  const worked = new Set(operation.data?.actions?.flatMap(action => [action.partId, action.replacementPartId]))

  function update(partId: string, next: WorkshopMove | undefined) {
    const result = recorded.flatMap(move => {
      const current = move.partId === partId ? next : moves.find(item => item.partId === move.partId)
      return current ? [current] : []
    })
    onChange(result)
  }

  return recorded.map(original => {
    const move = moves.find(item => item.partId === original.partId)
    const target = { kind: 'part' as const, id: original.partId }
    const holder = move && holderOf(move)
    const placement = move && placeMove(schema, placed, move)
    const selected = holder ? targetKey(holder) : ''
    const holderName = holder && historyTargetName(holder, rows, targetLabel, t)
    const recordedSide = move && documentsSide(move)
    const place = (key: string, slot: string, bikePosition?: string) =>
      update(original.partId, correctedMove(schema, placed, original, key, slot, bikePosition))
    return (
      <fieldset
        key={original.partId}
        className="grid gap-2 rounded-lg border border-neutral-200 p-2 dark:border-neutral-700"
      >
        <legend className="px-1 text-sm font-medium wrap-anywhere">
          {historyTargetName(target, rows, targetLabel, t)}
        </legend>
        {recordedSide && (
          <RecordedSidePlace move={move} name={holderName} holder={lookup(placed, holder)} schema={schema} />
        )}
        {move && !recordedSide && (
          <Destination
            schema={schema}
            parents={placement?.parents ?? []}
            rows={placed}
            typeKey={lookup(placed, target)?.typeKey}
            selected={selected}
            selectedLabel={holderName}
            currentSlot={move.slot ?? original.slot}
            positions={placement ? positionsFor(placement, move.slot) : []}
            occupantOf={placement?.occupantOf ?? (() => undefined)}
            slotKey={move.slot}
            bike={placement?.bike && { ...placement.bike, bikePosition: move.bikePosition }}
            stock
            onParent={place}
            onPlace={place}
            onSlot={slot => place(selected, slot, move.bikePosition)}
            onBikePosition={side => place(selected, move.slot ?? '', side)}
          />
        )}
        {recorded.length > 1 && !recordedSide && !worked.has(original.partId) && (
          <label className="flex cursor-pointer items-start gap-2 text-sm">
            <input
              type="checkbox"
              className="mt-0.5 size-4 shrink-0 accent-accent-DEFAULT"
              checked={!move}
              onChange={event => update(original.partId, event.target.checked ? undefined : original)}
            />
            {t('workshop.history.correction.notIncluded')}
          </label>
        )}
      </fieldset>
    )
  })
}
