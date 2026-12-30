import { hasNestedChoice } from './types'
import type { WorkshopRow } from '@/api/workshop'
import { holdsParts } from '@/lib/gearSchemaHelpers'
import { defaultsForType } from '../catalog/defaults'
import { position, type Slot, type Template } from '../catalog/model'
import {
  awaitsSetting,
  bikeFamilyOf,
  defaultsFor,
  fitsAdditionalSlot,
  isType,
  path,
  slotAvailability,
} from '../editor/catalog'
import { targetKey, usable } from '../rows'
import type { Application, Node, Picks } from './types'

export const childId = (parent: string, key: string) => (parent ? parent + '/' : '') + key
interface PlacementContext {
  input: Application
  picks: Picks
  nodes: Node[]
  byParent: Map<string, WorkshopRow[]>
  parts: Map<string, WorkshopRow>
  taken: Set<string>
  forbidden: Set<string>
}
export interface NodeLocation {
  id: string
  depth: number
  definition?: Template
  parent?: Node
  slot?: Slot
  oldParent?: WorkshopRow
  additional: boolean
  armIndex?: number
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
function remainingOccupants(
  mounted: WorkshopRow[],
  inPlace: (row: WorkshopRow) => boolean,
  taken: ReadonlySet<string>,
  armIndex?: number,
) {
  // Both arms can share one physical slot. Each keeps its own selection and child template.
  const atSlot = mounted.filter(inPlace)
  if (armIndex !== undefined) atSlot.sort((a, b) => (a.at.bikePosition ?? '').localeCompare(b.at.bikePosition ?? ''))
  return atSlot.filter((r, i) => (armIndex === undefined || armIndex === i) && !taken.has(r.target.id))
}

// A shared position lists its devices without choosing any of them for replacement.
function slotOccupants(
  context: PlacementContext,
  parent: Node | undefined,
  slot: Slot | undefined,
  occupants: WorkshopRow[],
) {
  const {
    input: { schema },
    byParent,
  } = context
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

export function resolvePlacement(context: PlacementContext, location: NodeLocation) {
  const { input, picks, nodes, byParent, parts, taken, forbidden } = context
  const { schema, target: root, inventory, language } = input
  const { id, depth, definition, parent, slot, oldParent, additional, armIndex } = location
  const pick = picks[id] ?? {}
  const owner = parent?.existing
  const mounted = owner ? (byParent.get(targetKey(owner.target)) ?? []) : []
  const prior = oldParent ? (byParent.get(targetKey(oldParent.target)) ?? []) : []
  const fits = (r: WorkshopRow) =>
    !!slot && (additional ? fitsAdditionalSlot(bikeFamilyOf(schema, r), slot) : isType(schema, r, slot.componentType))
  // A manually entered name is not evidence that a part occupies a standard bike position.
  const inPlace = (r: WorkshopRow) =>
    additional ? fits(r) && r.at.bikePosition === slot?.key : r.at.slot === slot?.key
  const occupants = slot ? remainingOccupants(mounted, inPlace, taken, armIndex) : []
  const { projection, projected, shared, sharing, occupant } = slotOccupants(context, parent, slot, occupants)
  const below =
    slot && !occupant && owner
      ? owner.target.kind === 'gear'
        ? inventory.filter(r => r.at.gearId === owner.target.id && !!r.at.parentId && !taken.has(r.target.id))
        : []
      : []
  const nested = below.filter(r =>
    additional ? inPlace(r) : r.at.position === slot?.key && !!parts.get(r.at.parentId ?? '')?.at.slot,
  )
  // Without a position of its own, or inside an assembly without one, a part may be the one meant here.
  const unplaced =
    slot && !occupant && !nested.length
      ? [
          ...mounted.filter(r => (additional ? !r.at.bikePosition : !r.at.slot) && !taken.has(r.target.id) && fits(r)),
          ...below.filter(r => (additional ? !r.at.bikePosition : !parts.get(r.at.parentId ?? '')?.at.slot) && fits(r)),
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
  function inheritsPosition() {
    return (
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
    )
  }
  const cover = nodes.find(node => node.covers === id && node.available !== 'excluded')
  function startingMode(): Node['mode'] {
    return slot
      ? (pick.mode ??
          (occupant
            ? 'keep'
            : !additional &&
                !sharing.length &&
                starts &&
                armIndex !== 1 &&
                !cover &&
                (inheritsPosition() || required(slot, depth, available, fill, definition))
              ? 'new'
              : 'skip'))
      : root
        ? 'keep'
        : 'new'
  }
  const mode = startingMode()
  function candidateParts() {
    return slot && !fill
      ? inventory.filter(row => {
          if (forbidden.has(row.target.id) || row === occupant || !usable(row)) return false
          if (mounted.includes(row) && inPlace(row)) return false
          if (!row.at.free && !mounted.includes(row) && !prior.includes(row) && !projected.includes(row)) return false
          if (!fits(row) || defaultsFor(schema, row).behavior === 'fill') return false
          return !definition || applies(schema, definition, row)
        })
      : []
  }
  const candidates = candidateParts()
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
      mode === 'skip' && !occupant && !sharing.length && !unplaced.length && !hasNestedChoice(picks, id)
        ? cover
        : undefined,
  }
  function findSource() {
    return shared
      ? undefined
      : (occupant ?? prior.find(r => inPlace(r) && (armIndex === undefined || r.at.bikePosition === pick.bikePosition)))
  }
  return { node, occupants, findSource }
}
