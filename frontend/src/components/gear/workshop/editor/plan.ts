import type {
  WorkshopAssemblyAction,
  WorkshopChange,
  WorkshopFill,
  WorkshopIdentityInput,
  WorkshopLocation,
  WorkshopMetric,
  WorkshopMove,
  WorkshopRef,
  WorkshopRow,
} from '@/api/workshop'
import { parseDecimal } from '@/lib/decimalInput'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { metricInput } from '@/lib/gearUsageMetrics'
import type { UnitSystem } from '@/lib/units'
import { compareChangeInstants } from '../changeTimeValue'
import {
  bikeFamilyOf,
  defaultsFor,
  isType,
  definitionOf,
  acceptsReplacement,
  layoutOf,
  metadata,
  parentKey,
  partDefaults,
  path,
  removalDisposition,
  renewedIdentity,
  technicalFields,
  slotsFor,
  takesOverIntervals,
  withRecorded,
  withType,
  withSerial,
} from './catalog'
import { placeOldPart, placeProblem, placePart, requiredSetup } from './placement'
import { identityCodeKeys, identityCodeProblem, partNumberKey } from '../identityCodes'
import { cleanLinks, linksProblem } from '../identityLinks'
import { setSizeOf, workProblem, type WorkProblem } from './workRules'
import { misfittingShare } from '../openingShare'
import { lookup, targetKey } from '../rows'
import { handlebarRemoteType, remoteFunctionsKey, remoteFunctionsOf, withExplicitRemoteFunctions } from './remoteValues'

type Place = Pick<WorkshopLocation, 'state' | 'gearId' | 'parentId' | 'free'>
/** A retired or used-up part has left service: it takes no work and no change of place. */
const inService = (at: Place) => at.state !== 'retired' && at.state !== 'consumed'
const placed = (at: Place) => !!(at.gearId || at.parentId)

/**
 * The changes the part editor makes, and when a part takes them. Menus, the
 * router and the plan all follow this table. A fill lives and ends in its
 * assembly: it is topped up, replaced or corrected, never moved on its own.
 */
const partIntents = {
  create: { fill: false, when: inService },
  edit: { fill: true, when: () => true },
  swap: { fill: true, when: at => inService(at) && placed(at) },
  transfer: { fill: false, when: inService },
  store: { fill: false, when: at => inService(at) && (placed(at) || !at.free) },
  retire: { fill: false, when: inService },
  reactivate: { fill: false, when: at => at.state === 'retired' },
  work: { fill: true, when: at => inService(at) && !!at.parentId },
} satisfies Record<string, { fill: boolean; when: (at: Place) => boolean }>

export type PartEditorIntent = keyof typeof partIntents
export const isPartIntent = (intent: string): intent is PartEditorIntent => Object.hasOwn(partIntents, intent)

/** Whether a part takes a change in the state it has at a moment. */
export function allowsIntent(
  schema: EffectiveGearSchema,
  row: WorkshopRow,
  intent: PartEditorIntent,
  at: Place = row.at,
) {
  return (partIntents[intent].fill || defaultsFor(schema, row).behavior !== 'fill') && partIntents[intent].when(at)
}

/** Whether a mounted part offers a swap; a fill on its assembly is topped up or replaced as work instead. */
export function offersSwap(schema: EffectiveGearSchema, row: WorkshopRow, at: Place) {
  const fills = defaultsFor(schema, row).behavior === 'fill' && allowsIntent(schema, row, 'work', at)
  return allowsIntent(schema, row, 'swap', at) && !fills
}

/** Changes that can be recorded for a past moment; whether the state then allows one shows once it is planned. */
export function retroactiveIntents(schema: EffectiveGearSchema, row: WorkshopRow): PartEditorIntent[] {
  const { behavior } = defaultsFor(schema, row)
  return (['swap', 'work', 'transfer', 'store', 'retire', 'edit'] as const).filter(intent =>
    intent === 'work' ? behavior === 'fill' || behavior === 'set' : partIntents[intent].fill || behavior !== 'fill',
  )
}

export interface EditorInput {
  intent: PartEditorIntent
  row?: WorkshopRow
  gearId?: string
  initialTypeKey?: string
  initialSlot?: string
  /** Preselected destination, as `gear:<id>` or `part:<id>`. */
  initialParent?: string
  /** Preselected replacement of a swap, e.g. the part whose way another one was in. */
  initialReplacement?: string
  inventory: readonly WorkshopRow[]
  equipment: readonly WorkshopRow[]
  at: string
  /** The chosen instant in the past, none for now; `at` moves on with the clock then. */
  pastAt?: string
}
export interface PartEditorContext {
  parent?: WorkshopRow
  slotKey?: string
  originalIdentity?: WorkshopIdentityInput
  copiedFields?: readonly string[]
  intent: PartEditorIntent
  source?: WorkshopRow
  target: WorkshopRef
  typeKey: string
  at: string
  isNew: boolean
  copyIntervals: boolean
  actions: readonly WorkshopAssemblyAction[]
  identity?: WorkshopIdentityInput
}
export interface FillDraft {
  choice?: 'keep' | 'discard' | 'renew'
  volume?: string
  unit?: string
  closed?: boolean
  purchaseGearId?: string
}
export interface Draft {
  origin?: string
  identity: WorkshopIdentityInput
  remoteFunctionsManuallySet?: boolean
  mountingRemoteFunctions?: { origin: string; values: string[] }
  parent: string
  slot: string
  /** The position a replacement takes when the replaced part had none and several fit. */
  swapSlot: string
  bikePosition?: string
  departurePosition?: string
  replacement: string
  disposition: 'store' | 'retire' | 'transfer' | 'exchange'
  children: Record<string, 'stay' | 'take' | 'store'>
  copy: string[]
  copyIntervals?: boolean
  fills: Record<string, FillDraft>
  count: string
  side: string
  position: string
  unknownSize: boolean
  note: string
  balances: Partial<Record<WorkshopMetric, string>>
  estimated: boolean
  shares: Partial<Record<WorkshopMetric, string>>
  setupConfirmed: boolean
}
function datedRemoteSource(schema: EffectiveGearSchema, { row, inventory, pastAt }: EditorInput) {
  return pastAt && row && isType(schema, row, handlebarRemoteType) ? (lookup(inventory, row.target) ?? row) : row
}

export function initialDraft(schema: EffectiveGearSchema, input: EditorInput): Draft {
  const { intent, gearId, initialTypeKey, initialSlot, initialParent, initialReplacement } = input
  const row = intent === 'create' ? input.row : datedRemoteSource(schema, input)
  const typeKey = row && intent === 'swap' ? (initialTypeKey ?? row.typeKey) : (initialTypeKey ?? '')
  const renewed = row && intent === 'swap' && typeKey === row.typeKey && defaultsFor(schema, row).behavior === 'fill'
  return {
    identity:
      row && intent === 'edit' ? metadata(row) : renewed ? renewedIdentity(schema, row) : withType(schema, typeKey),
    origin: intent === 'edit' ? JSON.stringify(row?.identity) : undefined,
    parent:
      initialParent ??
      (intent === 'create' && row ? targetKey(row.target) : gearId ? targetKey({ kind: 'gear', id: gearId }) : ''),
    slot: initialSlot ?? '',
    swapSlot: '',
    replacement: initialReplacement ?? '',
    disposition: intent === 'swap' ? removalDisposition(schema, row) : 'store',
    children: {},
    copy: [],
    fills: fillDefaults(schema, intent, row),
    count: '',
    side: '',
    position: '',
    unknownSize: false,
    note: '',
    balances: {},
    estimated: false,
    shares: {},
    setupConfirmed: false,
  }
}

/** The amount last used on a fill: its last refill, or its initial amount when it is renewed. */
function previousAmount(fill: WorkshopFill | undefined, renew: boolean): FillDraft {
  const last = fill?.lastRefill
  if (!renew && last?.volume && last.volume > 0) return { volume: String(last.volume), unit: last.unit ?? 'ml' }
  const ml = renew ? fill?.initialMl : last?.volumeMl
  return ml && ml > 0 ? { volume: String(Math.round(ml * 100) / 100), unit: 'ml' } : {}
}

/**
 * Prefills the amount of a refill with the last refill and that of a
 * renewed fill with the previous fill's initial amount.
 */
function fillDefaults(
  schema: EffectiveGearSchema,
  intent: PartEditorIntent,
  row: WorkshopRow | undefined,
): Record<string, FillDraft> {
  if (!row || (intent !== 'work' && intent !== 'swap') || defaultsFor(schema, row).behavior !== 'fill') return {}
  const main = previousAmount(row.fill, intent === 'swap')
  return main.volume ? { main } : {}
}

/** The amount a fill renewed alongside its assembly starts with: what the old one started with. */
export function renewedAmount(row: WorkshopRow): FillDraft {
  return previousAmount(row.fill, true)
}

function attach(partId: string, parent?: WorkshopRow, slot?: string, bikePosition?: string): WorkshopMove {
  if (!parent) return { partId }
  return {
    partId,
    ...(parent.target.kind === 'gear' ? { gearId: parent.target.id } : { parentId: parent.target.id }),
    ...(slot ? { slot } : {}),
    ...(bikePosition ? { bikePosition } : {}),
  }
}

function volume(d: FillDraft) {
  return { volume: parseDecimal(d.volume), unit: d.unit ?? 'ml', purchaseGearId: d.purchaseGearId || undefined }
}

/** The amount of a fill draft in millilitres; not a number while it is not one. */
export function fillMl(draft: FillDraft | undefined) {
  return parseDecimal(draft?.volume) * (draft?.unit === 'l' ? 1000 : 1)
}

function balances(input: Draft['balances'], units: UnitSystem) {
  return Object.fromEntries(
    Object.entries(input)
      .filter(([, v]) => v != null && v !== '')
      .map(([key, v]) => [key, metricInput(key, units).fromDisplay(parseDecimal(v))]),
  )
}

export function serializeIdentity(draft: WorkshopIdentityInput) {
  const input = withSerial(draft)
  const attributes = withExplicitRemoteFunctions(input.attributes ?? {})
  if (typeof attributes[partNumberKey] === 'string') attributes[partNumberKey] = attributes[partNumberKey].trim()
  const links = cleanLinks(input.links ?? [])
  return { ...input, name: input.name.trim(), attributes, links: links.length ? links : undefined }
}

type Problem =
  | 'time'
  | 'source'
  | 'type'
  | 'name'
  | 'parent'
  | 'slot'
  | 'occupied'
  | 'excluded'
  | 'misfit'
  | 'replacement'
  | 'exchange'
  | 'departure'
  | 'departureOccupied'
  | 'unavailable'
  | WorkProblem
  | 'fillChoice'
  | 'setup'
  | 'share'
  | 'field'
  | 'codes'
  | 'links'
  | 'history'
// The historical view may borrow today's details for a part before it was recorded.
function missingRemoteHistory(
  schema: EffectiveGearSchema,
  input: EditorInput,
  { primary, remoteFunctions }: Selection,
) {
  if (!primary || !(remoteFunctions || (input.intent === 'edit' && isType(schema, primary, handlebarRemoteType))))
    return false
  return (
    !primary.identity ||
    (input.pastAt && (!input.inventory.includes(primary) || (primary.at.state === 'unknown' && !primary.at.source)))
  )
}

export function planPart(schema: EffectiveGearSchema, input: EditorInput, d: Draft, units: UnitSystem = 'metric') {
  const selection = selectParts(schema, input, d)
  const { inventory, equipment, at, intent } = input
  const {
    source,
    swap,
    existing,
    isNew,
    primary,
    typeKey,
    target,
    id,
    defs,
    fill,
    sourceFill,
    srcParent,
    placement,
    creatingOrEditing,
    copyIntervals,
    identity,
    remoteFunctions,
  } = selection
  const { parent, slotKey } = placement
  const actions: WorkshopAssemblyAction[] = []
  const moves: WorkshopMove[] = []
  const changes: WorkshopChange[] = []
  const context: PartEditorContext = {
    intent,
    at,
    source,
    target,
    typeKey,
    isNew,
    identity,
    copyIntervals,
    actions,
    parent,
    slotKey,
    originalIdentity: isNew ? d.identity : undefined,
    copiedFields: d.copy,
  }
  const add = (kind: string, target: WorkshopRef, data: WorkshopChange['data']) =>
    changes.push({ kind, target, at, data })
  let problem: Problem | undefined
  function fail(issue: Problem) {
    problem ??= issue
  }
  if (intent === 'edit' && d.origin !== JSON.stringify(source?.identity)) fail('history')
  if (missingRemoteHistory(schema, input, selection)) fail('history')
  if (intent === 'edit' && fill !== sourceFill) fail('unavailable')
  if (!at || !Number.isFinite(Date.parse(at))) fail('time')
  if (intent !== 'create' && !source) fail('source')
  if (!typeKey || (creatingOrEditing && !schema.componentTypes?.some(t => t.key === typeKey))) fail('type')
  if (source && !allowsIntent(schema, source, intent)) fail('unavailable')
  if (swap && source && bikeFamilyOf(schema, source) !== bikeFamilyOf(schema, primary ?? { typeKey })) fail('misfit')
  if (swap && d.replacement && !(existing && acceptsReplacement(schema, srcParent, source, existing)))
    fail('replacement')
  if (identity) {
    if (!identity.name) fail('name')
    if (identity.freeFields?.some(f => !f.label.trim() || f.value === '' || f.value == null)) fail('field')
    if (identityCodeKeys.some(key => identityCodeProblem(key, identity.attributes?.[key]))) fail('codes')
    if (linksProblem(identity.links ?? [])) fail('links')
    if (!isNew && !primary?.identity) fail('history')
    add(isNew ? 'create' : 'edit', target, { identity })
  }
  const opening = balances(d.balances, units)
  const shares = balances(d.shares, units)
  if (creatingOrEditing && !fill && Object.keys(opening).length) {
    add('opening', target, { balances: opening, estimated: d.estimated })
    if (Object.keys(shares).length) {
      const since = source?.at.since
      if (!since || compareChangeInstants(since, at) >= 0 || misfittingShare(shares, opening)) fail('share')
      add('share', target, { balances: shares, since })
    }
  }
  const occupied = selection.mounting ? validatePlace(selection, fail) : undefined
  const setup = selection.mounting ? planSetup(selection, d, add, fail) : {}
  if (fill && isNew && !selection.mounting) fail('parent')
  const { departure, children, projected, companions } = planMoves(schema, selection, d, moves, fail)
  const reason = d.note.trim() || undefined
  const { setSize, needsClosure } = planWork(schema, selection, d, actions, fail)
  const affected = resolveFills(schema, inventory, moves, d, actions, add, fail)
  if (moves.length) {
    const moveTarget = moves.some(m => m.partId === id) ? target : { kind: 'part', id: moves[0].partId }
    add('move', moveTarget, { moves, actions, reason })
  } else if (actions.length) add('work', target, { actions })
  if (parent && Object.keys(setup).length)
    add('edit', parent.target, {
      identity: { ...metadata(parent), attributes: { ...metadata(parent).attributes, ...setup } },
    })
  if (source) {
    if (intent === 'retire' || (swap && !selection.previewOld && !sourceFill && d.disposition === 'retire'))
      add('status', source.target, { state: 'retired', reason })
    if (intent === 'reactivate' || (intent === 'store' && !parentKey(source)))
      add('status', source.target, { state: 'stored', reason })
  }
  const purchases = equipment.filter(
    p =>
      defs.sourceGearType &&
      path(schema.gearTypes, p.typeKey).includes(defs.sourceGearType) &&
      p.at.state !== 'retired',
  )
  return {
    ...context,
    context,
    changes,
    problem,
    discardOnly: selection.discardOnly,
    previewOld: selection.previewOld,
    srcParent,
    parents: placement.parents,
    parent,
    /** Positions to choose from, with the parts that hold them. */
    positions: placement.positions,
    bike: placement.bike,
    slotKey,
    occupantOf: placement.occupantOf,
    oldSlot: placement.oldSlot,
    /** The positions the change is blocked at, with the parts there. */
    occupied,
    setup,
    affected,
    children,
    projected,
    companions,
    sourceFill,
    fill,
    needsClosure,
    purchases,
    setSize,
    copyable: selection.copyable,
    departure,
    existing,
    remoteFunctions,
  }
}
export type Plan = ReturnType<typeof planPart>

function selectParts(schema: EffectiveGearSchema, input: EditorInput, d: Draft) {
  const { inventory, equipment, intent } = input
  const source = intent === 'create' ? undefined : datedRemoteSource(schema, input)
  const sourceDefs = source && defaultsFor(schema, source)
  const sourceFill = sourceDefs?.behavior === 'fill'
  const discardOnly = intent === 'swap' && sourceFill && d.replacement === 'discard'
  const swap = intent === 'swap' && !discardOnly
  const existing = swap && d.replacement ? inventory.find(r => r.target.id === d.replacement) : undefined
  const isNew = intent === 'create' || (swap && !d.replacement)
  const primary = isNew ? undefined : swap ? existing : source
  const typeKey = (isNew || intent === 'edit' ? d.identity.typeKey : primary?.typeKey) ?? ''
  const target: WorkshopRef = primary?.target ?? { kind: 'part', localRef: 'newPart' }
  const id = target.id ?? 'newPart'
  const defs = primary && intent !== 'edit' ? defaultsFor(schema, primary) : partDefaults(schema, typeKey)
  const fill = defs.behavior === 'fill'
  const srcParent = source && [...inventory, ...equipment].find(p => targetKey(p.target) === parentKey(source))
  // An existing part keeps the type path recorded with it; an edit may choose another type.
  const part = primary && intent !== 'edit' ? primary : { typeKey }
  const creatingOrEditing = isNew || intent === 'edit'
  // The old part keeps its own intervals for a later mounting; in storage they do not remind.
  const copyIntervals = swap && (d.copyIntervals ?? takesOverIntervals(schema, source, typeKey, existing))
  const incoming = existing ? metadata(existing) : d.identity
  const attributes = { ...incoming.attributes }
  const copyable = swap
    ? technicalFields(withRecorded(schema, existing, incoming), incoming).filter(
        f => f.key !== remoteFunctionsKey && source?.attributes?.[f.key] != null,
      )
    : []
  const copied = copyable.filter(f => d.copy.includes(f.key))
  for (const field of copied) attributes[field.key] = source?.attributes?.[field.key]
  const identity = creatingOrEditing || copied.length ? serializeIdentity({ ...incoming, attributes }) : undefined
  const remoteFunctions =
    primary && (swap || intent === 'transfer') && isType(schema, primary, handlebarRemoteType)
      ? mountingRemoteFunctions(primary, input.pastAt, d.mountingRemoteFunctions)
      : undefined
  const placement = placePart(schema, input, d, {
    source,
    swap,
    primary,
    part,
    attributes: identity?.attributes ?? primary?.attributes ?? primary?.identity?.attributes,
  })
  // Removing an unresolved lever here would prevent the preview from offering to continue half of a pair.
  const previewOld = !!(
    swap &&
    source &&
    placement.bike &&
    !source.at.bikePosition &&
    (!source.at.slot || bikeFamilyOf(schema, source) === 'shift_lever')
  )
  const mounting = swap || intent === 'transfer' || (intent === 'create' && !!placement.destKey)

  return {
    inventory,
    equipment,
    intent,
    source,
    swap,
    existing,
    remoteFunctions,
    isNew,
    primary,
    typeKey,
    target,
    id,
    defs,
    fill,
    sourceDefs,
    sourceFill,
    discardOnly,
    previewOld,
    srcParent,
    placement,
    creatingOrEditing,
    mounting,
    copyIntervals,
    copyable,
    identity,
  }
}

/** Use the dated inventory while leaving a manual selection attached to the part and time it was made for. */
function mountingRemoteFunctions(
  part: WorkshopRow,
  pastAt: string | undefined,
  draft: Draft['mountingRemoteFunctions'],
) {
  const recorded = remoteFunctionsOf(part.identity)
  const origin = JSON.stringify([targetKey(part.target), pastAt, recorded])
  return draft?.origin === origin ? draft : { origin, values: recorded }
}

type Selection = ReturnType<typeof selectParts>
type Fail = (issue: Problem) => void
type Add = (kind: string, target: WorkshopRef, data: WorkshopChange['data']) => void

/** Reports what keeps the part from its place, and which positions are taken by whom. */
function validatePlace(selection: Selection, fail: Fail) {
  const { problem, occupied } = placeProblem(selection.placement, selection)
  if (problem) fail(problem)
  return occupied
}

/**
 * Slot alternatives can require an explicit configuration change on the
 * parent. End the old restriction, move once, then set the new value.
 */
function planSetup({ placement, swap }: Selection, d: Draft, add: Add, fail: Fail) {
  const { parent } = placement
  const { setup, possible } = requiredSetup(placement, swap)
  if (!possible) fail('excluded')
  if (!parent || !Object.keys(setup).length) return setup
  if (!d.setupConfirmed) fail('setup')
  const attributes = { ...metadata(parent).attributes }
  for (const ref of Object.keys(setup)) delete attributes[ref]
  add('edit', parent.target, { identity: { ...metadata(parent), attributes } })
  return setup
}

/** The part that takes the place, as it stands there after the change. */
function arrived({ primary, id, typeKey, placement: { parent, slotKey, bike } }: Selection, name: string): WorkshopRow {
  const at: WorkshopLocation = {
    state: 'mounted',
    active: true,
    free: false,
    reminders: true,
    ...(parent?.target.kind === 'gear' ? { gearId: parent.target.id } : { parentId: parent?.target.id }),
    slot: slotKey,
    bikePosition: bike?.bikePosition,
  }
  const row = primary ?? {
    name,
    typeKey,
    review: 'none',
    target: { kind: 'part', id },
    today: at,
    totals: {},
    lifetime: {},
  }
  return { ...row, at }
}

function planMoves(schema: EffectiveGearSchema, selection: Selection, d: Draft, moves: WorkshopMove[], fail: Fail) {
  const { inventory, intent, source, swap, existing, id, sourceFill, mounting, placement } = selection
  const { parent, slot, slotKey } = placement
  const remounted =
    swap && !selection.previewOld && !sourceFill && (d.disposition === 'exchange' || d.disposition === 'transfer')
  const departure =
    remounted && source
      ? placeOldPart(schema, selection, d, source, existing, arrived(selection, d.identity.name))
      : undefined
  if (departure?.problem) fail(departure.problem)
  if (
    source &&
    !selection.previewOld &&
    (intent === 'swap' || intent === 'retire' || intent === 'store') &&
    parentKey(source)
  )
    moves.push(
      attach(source.target.id, departure?.destination, departure?.slotKey?.trim(), departure?.bike?.bikePosition),
    )
  if (mounting && parent) {
    moves.push({
      ...attach(id, parent, slotKey?.trim(), placement.bike?.bikePosition),
      // Only override the dated default when the user chose it. A refreshed preview
      // can then pick up a newer selection without replaying a stale suggestion.
      ...(selection.remoteFunctions && selection.remoteFunctions.origin === d.mountingRemoteFunctions?.origin
        ? { remoteFunctions: selection.remoteFunctions.values }
        : {}),
    })
  }
  // The preview binds each affected child's decision to its outgoing assembly and replacement.
  const handlebarSwap = swap && source && isType(schema, source, 'bike.handlebar')
  const armSwap = swap && source && bikeFamilyOf(schema, source) === 'crank_arm'
  const children =
    source && !handlebarSwap
      ? inventory.filter(
          p =>
            p.at.parentId === source.target.id &&
            !(swap && bikeFamilyOf(schema, p)) &&
            !(armSwap && isType(schema, p, 'bike.power_meter')),
        )
      : []
  const companions = companionsOf(schema, selection)
  const projected =
    mounting && slot?.projects
      ? inventory.filter(
          p =>
            !bikeFamilyOf(schema, p) &&
            parentKey(p) === placement.destKey &&
            p.target.id !== source?.target.id &&
            p.target.id !== id &&
            p.at.slot &&
            Object.values(slot.projects ?? {}).includes(p.at.slot),
        )
      : []
  for (const { row, slot } of companions)
    if (childChoice(d, companions, row) === 'take') moves.push({ partId: row.target.id, parentId: id, slot })
  for (const child of [...children, ...projected]) {
    const choice = childChoice(d, companions, child)
    if (choice === 'stay') continue
    if (defaultsFor(schema, child).behavior === 'fill') fail('unavailable')
    if (choice === 'store') moves.push(attach(child.target.id))
    if (choice === 'take') {
      const newSlot = projected.includes(child)
        ? Object.entries(slot?.projects ?? {}).find(([, v]) => v === child.at.slot)?.[0]
        : child.at.slot
      moves.push({ partId: child.target.id, parentId: id, slot: newSlot })
    }
  }

  return { departure, children, projected, companions }
}

/** A part recorded on the equipment at a position of the assembly that leaves, and its position in the assembly. */
interface Companion {
  row: WorkshopRow
  slot: string
}

/**
 * The parts that sit on an assembly but are recorded on the equipment itself, e.g. the front tire of a front wheel. They
 * go along when the assembly leaves, unless told otherwise. A fill has its own way of changing hands.
 */
function companionsOf(
  schema: EffectiveGearSchema,
  { source, srcParent, inventory, intent, id }: Selection,
): Companion[] {
  if (!source || !srcParent || (intent !== 'transfer' && intent !== 'store')) return []
  const projects = layoutOf(schema, srcParent)?.slots?.find(slot => slot.key === source.at.slot)?.projects ?? {}
  return Object.entries(projects).flatMap(([slot, outer]) => {
    if (inventory.some(row => row.at.parentId === id && row.at.slot === slot)) return []
    return inventory
      .filter(
        row =>
          row.target.id !== id &&
          row.at.slot === outer &&
          !bikeFamilyOf(schema, row) &&
          parentKey(row) === targetKey(srcParent.target) &&
          defaultsFor(schema, row).behavior !== 'fill' &&
          (!definitionOf(source)?.template || slotsFor(schema, source, row).some(fitting => fitting.key === slot)),
      )
      .map(row => ({ row, slot }))
  })
}

/** What happens to a part on the assembly: what was chosen, else it stays where it is recorded. */
export function childChoice(d: Pick<Draft, 'children'>, companions: readonly Companion[], row: WorkshopRow) {
  return d.children[row.target.id] ?? (companions.some(item => item.row === row) ? 'take' : 'stay')
}

function planWork(
  schema: EffectiveGearSchema,
  selection: Selection,
  d: Draft,
  actions: WorkshopAssemblyAction[],
  fail: Fail,
) {
  const { intent, source, swap, id, sourceDefs, sourceFill, fill, inventory, isNew } = selection
  const { parent, slot } = selection.placement
  const reason = d.note.trim() || undefined
  const setSize = source && setSizeOf(schema, source)
  const material = d.fills.main ?? {}
  const record = (action: WorkshopAssemblyAction, needsClosure = false) => {
    const problem = workProblem(action, { setSize, needsClosure })
    if (problem) fail(problem)
    actions.push(action)
  }
  if (intent === 'work' && source) {
    const base = { partId: source.target.id, parentId: source.at.parentId ?? '', note: reason }
    if (!base.parentId) fail('parent')
    if (sourceFill) {
      record({ ...base, kind: 'refill', ...volume(material) })
    } else if (sourceDefs?.behavior === 'set') {
      record({
        ...base,
        kind: 'partialReplacement',
        count: Number(d.count),
        confirmedUnknownSize: setSize === undefined && d.unknownSize,
        position: d.position.trim() || undefined,
        side: d.side.trim() || undefined,
      })
    } else actions.push({ ...base, kind: 'repair' })
  }
  if (selection.discardOnly && source)
    actions.push({ kind: 'discardFill', partId: source.target.id, parentId: source.at.parentId ?? '' })
  if (swap && source && sourceFill) {
    const base = { partId: source.target.id, parentId: source.at.parentId ?? '' }
    actions.push(fill ? { ...base, kind: 'renewFill', replacementPartId: id } : { ...base, kind: 'discardFill' })
  }
  const missing = (parentId: string, keys: string[] | undefined) =>
    keys?.some(k => !inventory.some(p => p.at.parentId === parentId && p.at.slot === k)) ?? false
  const needsClosure = !!(parent && missing(parent.target.id, slot?.requiresClosed))
  if (fill && isNew && parent) {
    record(
      {
        kind: 'initialFill',
        partId: id,
        parentId: parent.target.id,
        ...volume(material),
        confirmedClosed: !!material.closed,
      },
      needsClosure,
    )
  }

  return { setSize, needsClosure }
}

function resolveFills(
  schema: EffectiveGearSchema,
  inventory: readonly WorkshopRow[],
  moves: WorkshopMove[],
  d: Draft,
  actions: WorkshopAssemblyAction[],
  add: Add,
  fail: Fail,
) {
  // A sibling that leaves a closed assembly requires a decision on its fill,
  // including when it leaves because the parent itself is being replaced.
  if (!moves.length) return []
  const changedSlots = new Map<string, Set<string>>()
  const byId = new Map(inventory.map(r => [r.target.id, r]))
  for (const move of moves) {
    const from = byId.get(move.partId)?.at
    if (!from?.slot || !from.parentId || (from.parentId === move.parentId && from.slot === move.slot)) continue
    const keys = changedSlots.get(from.parentId) ?? new Set<string>()
    keys.add(from.slot)
    changedSlots.set(from.parentId, keys)
  }
  const affected = inventory.flatMap(p => {
    if (!p.at.parentId || defaultsFor(schema, p).behavior !== 'fill') return []
    const parentId = p.at.parentId
    const owner = byId.get(parentId)
    const required = owner?.identity?.definition.template?.slots?.find(s => s.key === p.at.slot)?.requiresClosed ?? []
    const changed = required.filter(key => changedSlots.get(parentId)?.has(key))
    if (!changed.length) return []
    const canClose = changed.every(key => moves.some(m => m.parentId === parentId && m.slot === key))
    return [{ row: p, parentId, canClose }]
  })
  const record = (action: WorkshopAssemblyAction) => {
    const problem = workProblem(action, { needsClosure: true })
    if (problem) fail(problem)
    actions.push(action)
  }
  for (const [index, { row, parentId, canClose }] of affected.entries()) {
    const partId = row.target.id
    const decision = d.fills[partId]
    if (!decision?.choice || (!canClose && decision.choice !== 'discard')) {
      fail('fillChoice')
      continue
    }
    if (decision.choice === 'keep') {
      record({ kind: 'keepFill', partId, parentId, confirmedClosed: !!decision.closed })
      continue
    }
    moves.push({ partId })
    if (decision.choice === 'renew') {
      const localRef = 'newFill' + index
      add('create', { kind: 'part', localRef }, { identity: serializeIdentity(renewedIdentity(schema, row)) })
      moves.push({ partId: localRef, parentId, slot: row.at.slot })
      actions.push({ kind: 'renewFill', partId, parentId, replacementPartId: localRef })
      record({
        kind: 'initialFill',
        partId: localRef,
        parentId,
        ...volume(decision),
        confirmedClosed: !!decision.closed,
      })
    } else actions.push({ kind: 'discardFill', partId, parentId })
  }

  return affected
}
