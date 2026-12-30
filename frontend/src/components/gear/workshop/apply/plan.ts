import { hasNestedChoice } from './types'
import type { WorkshopAssemblyAction, WorkshopChange, WorkshopMove, WorkshopRef, WorkshopRow } from '@/api/workshop'
import { parseDecimal } from '@/lib/decimalInput'
import { deepEqual } from '@/lib/deepEqual'
import { defaultsForType } from '../catalog/defaults'
import type { Slot, Template } from '../catalog/model'
import { allowsTemplatePart, bikeFamilyOf, parentKey } from '../editor/catalog'
import { additionalSlots, chooseBikePlace, type BikeFamily } from '../editor/bikePositions'
import { workProblem } from '../editor/workRules'
import { targetKey } from '../rows'
import { appendIdentityChanges, resolveIdentity } from './planIdentity'
import { applies, childId, type NodeLocation, resolvePlacement } from './planPlacement'
import type { Application, ErrorCode, Node, Picks, PlanProblem } from './types'
export { applies } from './planPlacement'
export type { Node } from './types'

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
  const { schema, target: root, inventory, template, at } = input
  const nodes: Node[] = []
  const problems: PlanProblem[] = []
  const fail = (code: ErrorCode, ...ids: string[]) => {
    if (!problems.some(p => p.code === code && deepEqual(p.nodes, ids))) problems.push({ code, nodes: ids })
  }
  const changes: WorkshopChange[] = [],
    after: WorkshopChange[] = [],
    services: WorkshopChange[] = []
  const identityEdits = { changes, after }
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
  const forbidden = new Set<string>()
  for (let parent = root; parent?.target.kind === 'part' && !forbidden.has(parent.target.id); ) {
    forbidden.add(parent.target.id)
    parent = inventory.find(p => p.target.id === parent?.at.parentId)
  }
  const placement = { input, picks, nodes, byParent, parts, taken, forbidden }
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

  function skipNode(node: Node, occupants: WorkshopRow[]) {
    const { id, mode, occupant, fill } = node
    if (mode === 'skip' || mode === 'store') {
      if (hasNestedChoice(picks, id)) fail('orphan', id)
      if (mode === 'store' && occupant) {
        if (occupants.length > 1) fail('multiple', id)
        moves.push({ partId: occupant.target.id })
        if (fill)
          actions.push({ kind: 'discardFill', partId: occupant.target.id, parentId: occupant.at.parentId ?? '' })
      }
      return true
    }
    return false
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
    const visitPlace = (key: string, armIndex?: number) =>
      visit({
        id: childId(node.id, key),
        depth: node.depth + 1,
        definition: nested,
        parent: node,
        slot: child,
        oldParent,
        additional,
        armIndex,
      })
    visitPlace(child.key, sharedArms ? 0 : undefined)
    if (sharedArms) {
      let second = child.key + ':2'
      while (slots.some(other => other.key === second)) second += ':2'
      visitPlace(second, 1)
    }
  }

  function visit(location: NodeLocation) {
    const { id, definition, slot } = location
    const { node, occupants, findSource } = resolvePlacement(placement, location)
    const { mode, existing, available } = node
    if (node.within) node.within.standsIn = true
    nodes.push(node)
    if (skipNode(node, occupants)) return
    if (available === 'excluded') fail('excluded', id)
    if (mode !== 'new' && !existing) {
      fail('part', id)
      return
    }
    if (slot?.template && !definition) fail('missing', id)
    if (existing && !existing.identity) fail('history', id)
    const source = findSource()
    const resolved = resolveIdentity(input, picks, node, source, nodes.length)
    node.target = resolved.target
    const uid = resolved.target.kind + '/' + targetId(resolved.target)
    if (used.has(uid)) fail('part', id)
    used.add(uid)
    if (!resolved.initial.name) fail('name', id)
    node.transfer = resolved.result
    node.identity = resolved.identity
    if (resolved.result.blocked) fail('defaults', id)
    services.push(...resolved.result.changes)
    const children = existing ? (byParent.get(targetKey(existing.target)) ?? []) : []
    appendIdentityChanges(at, node, resolved, children.length > 0, identityEdits)
    mountNode(node, occupants, resolved)
    visitChildren(node, source)
  }

  function mountNode(node: Node, occupants: WorkshopRow[], resolved: ReturnType<typeof resolveIdentity>) {
    const { id, parent, slot, mode, existing, pick, fill } = node
    const { identity, target, result } = resolved
    const typeKey = identity.typeKey
    const partId = targetId(target)
    const parentId = parent?.target && targetId(parent.target)
    if (!parent || !parentId || !slot) return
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

  function visitChildren(node: Node, source?: WorkshopRow) {
    const { id, existing, parent, slot, template: definition } = node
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
  function checkFill(n: Node, moved: ReadonlySet<string>) {
    const existing = n.existing
    if (!n.fill || !n.slot || !n.parent?.target || !n.target) return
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

  visit({ id: '', depth: 0, definition: template, additional: false })
  const moved = new Set<string>()
  for (const m of moves) {
    if (moved.has(m.partId))
      fail('part', ...nodes.filter(n => n.target && targetId(n.target) === m.partId).map(n => n.id))
    moved.add(m.partId)
  }
  for (const node of nodes) checkFill(node, moved)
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
