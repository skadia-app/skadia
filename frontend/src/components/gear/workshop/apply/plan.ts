import type {
  WorkshopAssemblyAction,
  WorkshopChange,
  WorkshopIdentityInput,
  WorkshopMove,
  WorkshopRef,
  WorkshopRow,
} from '@/api/workshop'
import { parseDecimal } from '@/lib/decimalInput'
import { deepEqual } from '@/lib/deepEqual'
import { withExplicitRemoteFunctions } from '../editor/remoteValues'
import { schemaAttributeDefaults, holdsParts } from '@/lib/gearSchemaHelpers'
import { defaultsForType } from '../catalog/defaults'
import { position, type Slot, type Template } from '../catalog/model'
import {
  allowsTemplatePart,
  awaitsSetting,
  bikeFamilyOf,
  defaultsFor,
  fitsAdditionalSlot,
  isType,
  metadata,
  parentKey,
  path,
  slotAvailability,
  takesOverIntervals,
} from '../editor/catalog'
import { additionalSlots, chooseBikePlace, type BikeChoice, type BikeFamily } from '../editor/bikePositions'
import { workProblem } from '../editor/workRules'
import { usable, targetKey } from '../rows'
import { transfer, type TransferResult } from './transfer'
import { type Application, type Picks, type PickSlot } from './types'

type ErrorCode =
  | 'chooseSide'
  | 'time'
  | 'target'
  | 'name'
  | 'orphan'
  | 'occupied'
  | 'part'
  | 'excluded'
  | 'cycle'
  | 'defaults'
  | 'history'
  | 'volume'
  | 'fill'
  | 'store'
  | 'missing'
  | 'speed'
  | 'multiple'
  | 'open'
/** Something that keeps the template from being applied, with the positions it is about. */
interface PlanProblem {
  code: ErrorCode
  nodes: string[]
}
export interface Node {
  id: string
  /** The position; inside an assembly the side it takes on the equipment, e.g. the front tire. */
  title: string
  /** The title with the assembly holding the position, which tells it from the same place on the equipment. */
  label: string
  depth: number
  slot?: Slot
  additional?: boolean
  bike?: BikeChoice
  template?: Template
  pick: PickSlot
  mode: NonNullable<PickSlot['mode']>
  available: 'offered' | 'optional' | 'excluded'
  /** A setting the position depends on is still open, so nothing says yet that a part belongs here. */
  awaitsSetting: boolean
  occupant?: WorkshopRow
  /** A shared device position keeps all its occupants when another one is added. */
  sharing: WorkshopRow[]
  /**
   * Parts mounted on the same owner without a position whose type fits this empty position: one of them may
   * already be here, so the position is not shown as empty. It stays open until the part is placed.
   */
  unplaced: WorkshopRow[]
  /** Parts mounted on equipment through one of its assemblies at this position, e.g. a tyre on its wheel. */
  nested: WorkshopRow[]
  existing?: WorkshopRow
  candidates: WorkshopRow[]
  identity?: WorkshopIdentityInput
  target?: WorkshopRef
  transfer?: TransferResult
  fill: boolean
  /** The position of the equipment that this one inside an assembly takes, e.g. the front tire of the front wheel. */
  covers?: string
  /** The position inside a chosen assembly that stands for this one, so that a place is offered only once. */
  within?: Node
  /** Whether this position inside an assembly stands for the direct one it covers. */
  standsIn?: boolean
  needsClosure?: boolean
  parent?: Node
}
/**
 * Whether an empty position of a newly created owner starts as a new part: every unconditional or matching position
 * of the template itself, except alternatives, fillings and positions whose sub-template is unavailable.
 */
function required(slot: Slot, depth: number, available: string, fill: boolean, definition?: Template) {
  return depth === 1 && available === 'offered' && !slot.alternative && !fill && !(slot.template && !definition)
}
export function applies(schema: Application['schema'], template: Template, row: WorkshopRow) {
  if (!usable(row)) return false
  if (row.target.kind === 'part') return !!template.componentType && isType(schema, row, template.componentType)
  const gear = schema.gearTypes.find(g => g.key === row.typeKey)
  return (
    !!template.gearType &&
    !!gear &&
    path(schema.gearTypes, row.typeKey).includes(template.gearType) &&
    holdsParts(gear.defaultAssignmentRoleKey) &&
    gear.scope === schema.gearTypes.find(g => g.key === template.gearType)?.scope
  )
}
/**
 * Whether a position of the template itself stays empty. Inside a chosen assembly this is the position that takes its
 * place. One that an assembly already fills, like a tyre on its
 * wheel, is not empty, and one that a part without a position may already fill waits until that part is placed.
 */
export function staysEmpty(node: Node) {
  return (
    (node.depth === 1 ? !node.within : !!node.standsIn) &&
    node.mode === 'skip' &&
    node.available !== 'excluded' &&
    !node.occupant &&
    !node.sharing.length &&
    !node.unplaced.length &&
    !node.nested.length
  )
}
const childId = (parent: string, key: string) => (parent ? parent + '/' : '') + key
function targetId(ref: WorkshopRef) {
  return ref.localRef ?? ref.id ?? ''
}
function templateBikePlace(node: Node, slot: Slot, family: BikeFamily) {
  return chooseBikePlace(
    family,
    [slot],
    !!node.additional,
    slot.key,
    node.pick.bikePosition,
    // A template can suggest a side in the part details, but applying it must confirm the actual arm position.
    family === 'crank_arm' ? undefined : node.identity?.attributes,
  )
}

export function planApplication(input: Application, picks: Picks) {
  const { schema, target: root, inventory, template, at, language } = input
  const nodes: Node[] = []
  const problems: PlanProblem[] = []
  const fail = (code: ErrorCode, ...ids: string[]) => {
    if (!problems.some(p => p.code === code && deepEqual(p.nodes, ids))) problems.push({ code, nodes: ids })
  }
  const changes: WorkshopChange[] = [],
    after: WorkshopChange[] = [],
    services: WorkshopChange[] = []
  const moves: WorkshopMove[] = [],
    actions: WorkshopAssemblyAction[] = []
  const used = new Set<string>()
  const taken = new Set(Object.values(picks).flatMap(p => (p.mode === 'existing' && p.id ? [p.id] : [])))
  const claims = new Map<string, string>()
  const alternatives = new Map<string, Slot>()
  const byParent = new Map<string, WorkshopRow[]>()
  for (const row of inventory) {
    const owner = parentKey(row)
    const children = byParent.get(owner) ?? []
    children.push(row)
    byParent.set(owner, children)
  }
  const parts = new Map(inventory.filter(row => row.target.kind === 'part').map(row => [row.target.id, row]))
  // Parts mounted on equipment through an assembly hold the position their assembly projects onto it, if any.
  function nestedOn(owner: WorkshopRow) {
    return owner.target.kind === 'gear'
      ? inventory.filter(r => r.at.gearId === owner.target.id && !!r.at.parentId && !taken.has(r.target.id))
      : []
  }
  const forbidden = new Set<string>()
  for (let parent = root; parent?.target.kind === 'part' && !forbidden.has(parent.target.id); ) {
    forbidden.add(parent.target.id)
    parent = inventory.find(p => p.target.id === parent?.at.parentId)
  }
  if (!Number.isFinite(Date.parse(at))) fail('time')
  if (root && !applies(schema, template, root)) fail('target')
  function claim(key: string, id: string) {
    const rival = claims.get(key)
    if (rival != null && rival !== id) fail('occupied', rival, id)
    else claims.set(key, id)
  }
  function claimSlot(id: string, parent: Node, parentId: string, slot: Slot, family: BikeFamily | undefined) {
    if (slot.alternative) {
      const key = parentId + '/alternative/' + slot.alternative
      if (alternatives.get(key) !== slot) {
        claim(key, id)
        alternatives.set(key, slot)
      }
    }
    if (!slot.multiple) {
      claim(parentId + '/slot/' + slot.key, id)
      const project = parent.slot?.projects?.[slot.key]
      if (!family && project && parent.parent?.target) claim(targetId(parent.parent.target) + '/slot/' + project, id)
    }
  }

  /** A shared bike slot or an unresolved pair needs a decision in the preview before any removal. */
  function prepareSlot(
    node: Node,
    slot: Slot,
    family: BikeFamily | undefined,
    occupants: WorkshopRow[],
    parentId: string,
    partId: string,
  ) {
    const { id, pick, fill, occupant } = node
    if (family) {
      node.bike = templateBikePlace(node, slot, family)
      if (!node.bike.bikePosition) fail('chooseSide', id)
      return
    }
    if (!occupant) return
    if (occupants.length > 1) fail('multiple', id)
    if (!pick.store) fail('store', id)
    moves.push({ partId: occupant.target.id })
    if (fill) actions.push({ kind: 'renewFill', partId: occupant.target.id, parentId, replacementPartId: partId })
  }

  function remainingOccupants(mounted: WorkshopRow[], inPlace: (row: WorkshopRow) => boolean, armIndex?: number) {
    // Both arms can share one physical slot. Each keeps its own selection and child template.
    const atSlot = mounted.filter(inPlace)
    if (armIndex !== undefined) atSlot.sort((a, b) => (a.at.bikePosition ?? '').localeCompare(b.at.bikePosition ?? ''))
    return atSlot.filter((r, i) => (armIndex === undefined || armIndex === i) && !taken.has(r.target.id))
  }

  // A shared position lists its devices without choosing any of them for replacement.
  function slotOccupants(parent: Node | undefined, slot: Slot | undefined, occupants: WorkshopRow[]) {
    const projection = slot && parent?.slot?.projects?.[slot.key]
    const direct = projection && parent?.parent?.existing
    const projected = direct ? (byParent.get(targetKey(direct.target)) ?? []).filter(r => r.at.slot === projection) : []
    const shared =
      slot?.multiple &&
      (bikeFamilyOf(schema, { typeKey: slot.componentType }) === 'handlebar_remote' ||
        isType(schema, { typeKey: slot.componentType }, 'bike.power_meter'))
    const sharing = shared ? occupants : []
    const occupant = shared ? undefined : occupants[0]
    return { projection, projected, shared, sharing, occupant }
  }

  function visitSlot(
    node: Node,
    child: Slot,
    slots: Slot[],
    nested: Template | undefined,
    oldParent: WorkshopRow | undefined,
    additional: boolean,
  ) {
    const sharedArms = child.multiple && bikeFamilyOf(schema, { typeKey: child.componentType }) === 'crank_arm'
    const visitPlace = (key: string, index?: number) =>
      visit(childId(node.id, key), node.depth + 1, nested, node, child, oldParent, additional, index)
    visitPlace(child.key, sharedArms ? 0 : undefined)
    if (sharedArms) {
      let second = child.key + ':2'
      while (slots.some(other => other.key === second)) second += ':2'
      visitPlace(second, 1)
    }
  }

  function visit(
    id: string,
    depth: number,
    definition?: Template,
    parent?: Node,
    slot?: Slot,
    oldParent?: WorkshopRow,
    additional = false,
    armIndex?: number,
  ) {
    const pick = picks[id] ?? {}
    const owner = parent?.existing
    const mounted = owner ? (byParent.get(targetKey(owner.target)) ?? []) : []
    const prior = oldParent ? (byParent.get(targetKey(oldParent.target)) ?? []) : []
    const fits = (r: WorkshopRow) =>
      !!slot && (additional ? fitsAdditionalSlot(bikeFamilyOf(schema, r), slot) : isType(schema, r, slot.componentType))
    // A manually entered name is not evidence that a part occupies a standard bike position.
    const inPlace = (r: WorkshopRow) =>
      additional ? fits(r) && r.at.bikePosition === slot?.key : r.at.slot === slot?.key
    const occupants = slot ? remainingOccupants(mounted, inPlace, armIndex) : []
    const { projection, projected, shared, sharing, occupant } = slotOccupants(parent, slot, occupants)
    const below = slot && !occupant && owner ? nestedOn(owner) : []
    const nested = below.filter(r =>
      additional ? inPlace(r) : r.at.position === slot?.key && !!parts.get(r.at.parentId ?? '')?.at.slot,
    )
    // Without a position of its own, or inside an assembly without one, a part may be the one meant here.
    const unplaced =
      slot && !occupant && !nested.length
        ? [
            ...mounted.filter(
              r => (additional ? !r.at.bikePosition : !r.at.slot) && !taken.has(r.target.id) && fits(r),
            ),
            ...below.filter(
              r => (additional ? !r.at.bikePosition : !parts.get(r.at.parentId ?? '')?.at.slot) && fits(r),
            ),
          ]
        : []
    const settings = parent?.identity?.attributes ?? {}
    const available = slot ? slotAvailability(slot, settings) : 'offered'
    const defaults = slot ? defaultsForType(schema, slot.componentType) : undefined
    const fill = defaults?.behavior === 'fill'
    const starts = !root || input.fresh
    // The same place directly on the equipment, e.g. the front tire next to the one of the front wheel.
    const outer = projection ? parent?.parent?.template?.slots?.find(s => s.key === projection) : undefined
    const covers = outer && childId(parent?.parent?.id ?? '', outer.key)
    // Inside the assembly it starts as the direct position would, unless somebody decided about that one.
    const inherits =
      !!slot &&
      !!outer &&
      !!covers &&
      !picks[covers]?.mode &&
      !unplaced.length &&
      available !== 'excluded' &&
      required(
        { ...slot, alternative: slot.alternative ?? outer.alternative },
        depth - 1,
        slotAvailability(outer, parent?.parent?.identity?.attributes ?? {}),
        fill,
        definition,
      )
    const cover = nodes.find(node => node.covers === id && node.available !== 'excluded')
    const mode = slot
      ? (pick.mode ??
        (occupant
          ? 'keep'
          : !additional &&
              !sharing.length &&
              starts &&
              armIndex !== 1 &&
              !cover &&
              (inherits || required(slot, depth, available, fill, definition))
            ? 'new'
            : 'skip'))
      : root
        ? 'keep'
        : 'new'
    const candidates =
      slot && !fill
        ? inventory.filter(row => {
            if (forbidden.has(row.target.id) || row === occupant || !usable(row)) return false
            if (mounted.includes(row) && inPlace(row)) return false
            if (!row.at.free && !mounted.includes(row) && !prior.includes(row) && !projected.includes(row)) return false
            if (!fits(row) || defaultsFor(schema, row).behavior === 'fill') return false
            return !definition || applies(schema, definition, row)
          })
        : []
    const existing = !slot
      ? root
      : mode === 'keep'
        ? occupant
        : mode === 'existing'
          ? candidates.find(r => r.target.id === pick.id)
          : undefined
    const place = outer ?? slot
    const baseTitle = place ? position(place, schema, language) : (root?.name ?? '')
    const title = armIndex === undefined ? baseTitle : `${baseTitle} (${armIndex + 1})`
    const node: Node = {
      id,
      title,
      label: parent?.slot ? `${title} (${parent.title})` : title,
      depth,
      slot,
      additional,
      parent,
      template: definition,
      mode,
      pick,
      available,
      awaitsSetting: !!slot && awaitsSetting(slot, settings),
      occupant,
      sharing,
      unplaced,
      nested,
      candidates,
      existing,
      fill,
      covers,
      // Parts that only the direct position can account for keep it, and so does a choice made there.
      within:
        mode === 'skip' &&
        !occupant &&
        !sharing.length &&
        !unplaced.length &&
        !Object.keys(picks).some(key => key.startsWith(id + '/') && picks[key].mode !== 'skip')
          ? cover
          : undefined,
    }
    if (node.within) node.within.standsIn = true
    nodes.push(node)
    if (mode === 'skip' || mode === 'store') {
      if (Object.entries(picks).some(([key, p]) => key.startsWith(id + '/') && p.mode !== 'skip')) fail('orphan', id)
      if (mode === 'store' && occupant) {
        if (occupants.length > 1) fail('multiple', id)
        moves.push({ partId: occupant.target.id })
        if (fill)
          actions.push({ kind: 'discardFill', partId: occupant.target.id, parentId: occupant.at.parentId ?? '' })
      }
      return
    }
    if (available === 'excluded') fail('excluded', id)
    if (mode !== 'new' && !existing) {
      fail('part', id)
      return
    }
    if (slot?.template && !definition) fail('missing', id)
    if (existing && !existing.identity) fail('history', id)
    const typeKey =
      existing?.typeKey ?? slot?.componentType ?? input.rootType ?? template.componentType ?? template.gearType ?? ''
    const gear = !slot && !!template.gearType
    const target: WorkshopRef = existing?.target ?? {
      kind: gear ? 'gear' : 'part',
      localRef: slot ? 'templatePart' + nodes.length : 'templateRoot',
    }
    node.target = target
    const partId = targetId(target)
    const parentId = parent?.target && targetId(parent.target)
    const uid = target.kind + '/' + partId
    if (used.has(uid)) fail('part', id)
    used.add(uid)
    const current = existing ? metadata(existing) : undefined
    const base = existing
      ? (current?.attributes ?? existing.attributes ?? {})
      : schemaAttributeDefaults(
          gear ? schema.gearTypes : (schema.componentTypes ?? []),
          typeKey,
          gear ? schema.gearAttributeDefaults : schema.componentAttributeDefaults,
        )
    const applyDefinition =
      !slot ||
      mode !== 'keep' ||
      Object.keys(picks).some(k => k.startsWith(id + '/') && picks[k].mode !== 'skip') ||
      !!pick.attributes
    const initial: WorkshopIdentityInput = {
      ...current,
      typeKey,
      condition: current?.condition ?? 'new',
      templateKey: applyDefinition ? (definition?.key ?? current?.templateKey) : current?.templateKey,
      name: (existing?.name ?? pick.name ?? title).trim(),
      attributes: { ...base, ...pick.attributes },
    }
    if (!initial.name) fail('name', id)
    const previous = prior.find(r => inPlace(r) && (armIndex === undefined || r.at.bikePosition === pick.bikePosition))
    const source = shared ? undefined : (occupant ?? previous)
    const result = transfer(
      {
        ...input,
        target,
        identity: initial,
        existing,
        mounting: mode === 'existing',
        slot,
        template: definition,
        slotTemplate: parent?.template,
        source: source !== existing ? source : undefined,
        copyIntervals: source !== existing && takesOverIntervals(schema, source, typeKey, existing),
      },
      pick.decisions,
    )
    node.transfer = result
    const identity = { ...initial, attributes: result.attributes }
    node.identity = identity
    if (result.blocked) fail('defaults', id)
    services.push(...result.changes)
    const children = existing ? (byParent.get(targetKey(existing.target)) ?? []) : []
    if (!existing) {
      changes.push({ kind: 'create', target, at, data: { identity, skipAttributeDefaults: true } })
    } else if (
      identity.templateKey !== current?.templateKey ||
      !deepEqual(withExplicitRemoteFunctions(base), identity.attributes) ||
      (applyDefinition && definition && !deepEqual(existing.identity?.definition.template, definition))
    ) {
      const edit = { kind: 'edit', target, at, data: { identity } }
      // With a previously unconfigured assembly the physical edges can be
      // assigned names before turning on its slot constraints.
      const conditional = new Set(definition?.slots?.flatMap(s => s.when?.map(c => c.ref) ?? []))
      const changed = [...conditional].filter(k => !deepEqual(current?.attributes?.[k], identity.attributes[k]))
      if (
        children.length &&
        definition &&
        !current?.templateKey &&
        !definition.slots?.some(s => s.requiresClosed?.length)
      )
        after.push(edit)
      else if (children.length && current?.templateKey && current.templateKey === definition?.key && changed.length) {
        // Make changing conditions optional for the single atomic set of moves.
        // This keeps the outgoing and incoming alternatives valid at their own boundaries.
        const attributes = { ...current.attributes }
        for (const key of changed) delete attributes[key]
        changes.push({ ...edit, data: { identity: { ...current, attributes } } })
        after.push(edit)
      } else changes.push(edit)
    }
    if (parent && parentId && slot) {
      const family = bikeFamilyOf(schema, existing ?? { typeKey })
      claimSlot(id, parent, parentId, slot, family)
      const expected = slot.speedAttribute && parent.identity?.attributes?.[slot.speedAttribute]
      const speed = defaultsForType(schema, typeKey).speedAttribute
      const actual = speed && identity.attributes[speed]
      if (expected && actual && expected !== actual) fail('speed', id)
      if (mode !== 'keep') {
        prepareSlot(node, slot, family, occupants, parentId, partId)
        moves.push({
          partId,
          ...(parent.target?.kind === 'gear' ? { gearId: parentId } : { parentId }),
          slot: slot.key,
          ...(result.remoteFunctions && { remoteFunctions: result.remoteFunctions }),
          ...(node.bike?.bikePosition ? { bikePosition: node.bike.bikePosition } : {}),
        })
        if (fill) {
          const work: WorkshopAssemblyAction = {
            kind: 'initialFill',
            partId,
            parentId,
            confirmedClosed: !!pick.closed,
            volume: parseDecimal(pick.volume),
            unit: pick.unit ?? 'ml',
          }
          // Whether the closed assembly has to be confirmed shows once every move is known.
          if (workProblem(work)) fail('volume', id)
          actions.push(work)
        }
      }
      const side = mode === 'keep' ? existing?.at.bikePosition : node.bike?.bikePosition
      if (family === 'crank_arm' && side) claim(parentId + '/arm/' + side, id)
    }
    if (!definition) return
    for (let ancestor = parent; ancestor; ancestor = ancestor.parent) {
      if (ancestor.template?.key === definition.key) {
        fail('cycle', id)
        return
      }
    }
    const held = new Set((existing ? (byParent.get(targetKey(existing.target)) ?? []) : []).map(row => row.at.slot))
    // Assemblies come first: whether a direct position is needed depends on them. The order of the template stays.
    const recorded = (definition.slots ?? []).filter(child =>
      allowsTemplatePart(schema, definition, child.componentType, existing),
    )
    const extras = additionalSlots(existing, definition.key).filter(extra => !recorded.some(s => s.key === extra.key))
    const slots = [...recorded, ...extras]
    const begin = nodes.length
    const visited = new Map<Slot, Node[]>()
    for (const child of [...slots].sort((a, b) => Number(!!b.projects) - Number(!!a.projects))) {
      // E.g. no cassette on a front wheel, unless one is already there.
      if (slot?.omits?.includes(child.key) && !held.has(child.key)) continue
      const nested = child.template ? schema.templates?.find(t => t.key === child.template) : undefined
      const first = nodes.length
      visitSlot(node, child, slots, nested, source !== existing ? source : undefined, extras.includes(child))
      visited.set(child, nodes.slice(first))
    }
    nodes.splice(begin, nodes.length - begin, ...slots.flatMap(child => visited.get(child) ?? []))
  }
  visit('', 0, template)
  const moved = new Set<string>()
  for (const m of moves) {
    if (moved.has(m.partId))
      fail('part', ...nodes.filter(n => n.target && targetId(n.target) === m.partId).map(n => n.id))
    moved.add(m.partId)
  }
  for (const n of nodes) {
    const existing = n.existing
    if (!n.fill || !n.slot || !n.parent?.target || !n.target) continue
    const parentId = targetId(n.parent.target)
    const before = byParent.get(targetKey({ kind: 'part', id: parentId })) ?? []
    let changed = false
    for (const required of n.slot.requiresClosed ?? []) {
      const prev = before.filter(p => p.at.slot === required)
      const unmounted = prev.some(p => moved.has(p.target.id))
      changed ||= unmounted
      if (prev.some(p => !moved.has(p.target.id)) || moves.some(m => m.parentId === parentId && m.slot === required))
        continue
      if (unmounted) fail('open', n.id)
      else if (n.mode === 'new') n.needsClosure = true
    }
    if (existing && n.mode === 'keep' && changed) {
      n.needsClosure = true
      actions.push({ kind: 'keepFill', partId: existing.target.id, parentId, confirmedClosed: !!n.pick.closed })
    }
    if (n.needsClosure && !n.pick.closed) fail('fill', n.id)
  }
  if (moves.length) {
    const target = nodes.find(n => n.target && targetId(n.target) === moves[0].partId)?.target ?? {
      kind: 'part',
      id: moves[0].partId,
    }
    changes.push({ kind: 'move', target, at, data: { moves, actions } })
  }
  const ordered = [...changes, ...after, ...services]
  return {
    nodes,
    problems,
    errors: [...new Set(problems.map(problem => problem.code))],
    changes: problems.length ? [] : ordered,
  }
}
