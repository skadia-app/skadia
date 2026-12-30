import type { PartDefaults } from '@/lib/generatedGearSchema'
import type { WorkshopIdentity, WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import { deepEqual } from '@/lib/deepEqual'
import { componentTypeAttributes, typeForNew } from '@/lib/gearSchemaHelpers'
import {
  bikeFamilyOf,
  crankCarrier,
  defaultsFor,
  definitionOf,
  fittingSlots,
  isType,
  layoutOf,
  parentKey,
  slotsFor,
} from '../editor/catalog'
import { additionalSlots, isCrankArmSide } from '../editor/bikePositions'
import { key, overridesOf, patchOverride, type Slot, type Template } from './model'
import { targetKey } from '../rows'

export type Definitions = (row: WorkshopRow) => Pick<PartDefaults, 'tasks' | 'measurements'> | undefined
export interface Source {
  row: WorkshopRow
  fields: ReturnType<typeof componentTypeAttributes>
  defaults: ReturnType<typeof defaultsFor>
  parent: string
}

/** The parts mounted on the equipment or assembly now, from the outside in. */
export function sources(
  schema: EffectiveGearSchema,
  root: WorkshopRow,
  inventory: readonly WorkshopRow[],
  definitions?: Definitions,
) {
  const entries: Source[] = []
  const children = new Map<string, WorkshopRow[]>()
  for (const item of inventory) {
    const row = { ...item, at: item.today }
    const holder = parentKey(row)
    if (!holder || row.at.state === 'retired' || row.at.state === 'consumed') continue
    children.set(holder, [...(children.get(holder) ?? []), row])
  }
  const parents = [root]
  const seen = new Set<string>([targetKey(root.target)])
  for (const parent of parents) {
    for (const row of children.get(targetKey(parent.target)) ?? []) {
      if (seen.has(targetKey(row.target))) continue
      seen.add(targetKey(row.target))
      const fields = componentTypeAttributes(schema, row.typeKey, row.attributes).filter(
        a => a.key !== 'serial_number' && row.attributes?.[a.key] != null,
      )
      entries.push({
        row,
        fields,
        defaults: definitions?.(row) ?? defaultsFor(schema, row),
        parent: targetKey(parent.target),
      })
      parents.push(row)
    }
  }
  return entries
}

/** A position of a new template with the parts mounted there now; none for a free position. */
interface CapturedPosition {
  slot: Slot
  rows: WorkshopRow[]
}
export interface CapturedHolder {
  row: WorkshopRow
  origin?: Template
  positions: CapturedPosition[]
}

function captureSlots(schema: EffectiveGearSchema, row: WorkshopRow, omitted?: readonly string[]) {
  // An available personal template is not an applied layout on an older crankset.
  const origin = crankCarrier(schema, row) ? definitionOf(row)?.template : layoutOf(schema, row)
  const layout = (origin?.slots ?? []).filter(slot => !omitted?.includes(slot.key))
  if (bikeFamilyOf(schema, row) === 'crank_arms') {
    for (const slot of additionalSlots(row, origin?.key))
      if (!omitted?.includes(slot.key) && !layout.some(s => s.key === slot.key)) layout.push(slot)
  }
  return { origin, layout }
}

/**
 * The layout of the equipment and of each assembly on it: the known positions in their order, with their sides, the
 * free ones included, then parts mounted elsewhere under the position recorded for them.
 */
export function capturedLayout(
  schema: EffectiveGearSchema,
  root: WorkshopRow,
  items: readonly Source[],
): CapturedHolder[] {
  const holders = [root, ...items.map(item => item.row)].filter(
    (row, index) => !index || items.some(item => item.parent === targetKey(row.target)),
  )
  const result: CapturedHolder[] = []
  // Positions an assembly does not have where it is mounted, such as the cassette of a front wheel.
  const omitted = new Map<string, readonly string[]>()
  for (const row of holders) {
    const id = targetKey(row.target)
    const { origin, layout } = captureSlots(schema, row, omitted.get(id))
    const parts = items.filter(item => item.parent === id).map(item => item.row)
    const at = new Map<string, WorkshopRow[]>()
    const loose: WorkshopRow[] = []
    for (const part of parts) {
      const slot = part.at.slot
      if (slot && layout.some(item => item.key === slot)) at.set(slot, [...(at.get(slot) ?? []), part])
      else loose.push(part)
    }
    // Without a recorded side a part takes the position only if no other one is possible.
    const dropped = new Set<string>()
    const free: WorkshopRow[] = []
    for (const part of loose) {
      const open = part.at.position || part.at.slot ? [] : fittingSlots(schema, { slots: layout }, part)
      const fitting = open.filter(slot => !at.get(slot.key)?.length)
      const rivals = loose.filter(other => fitting.some(slot => isType(schema, other, slot.componentType)))
      if (fitting.length === 1 && rivals.length === 1) {
        at.set(fitting[0].key, [part])
        continue
      }
      if (rivals.length >= fitting.length) for (const slot of fitting) dropped.add(slot.key)
      free.push(part)
    }
    const positions = layout
      .filter(slot => !dropped.has(slot.key))
      .map(slot => ({ slot, rows: at.get(slot.key) ?? [] }))
    for (const { slot, rows } of positions)
      for (const part of rows) omitted.set(targetKey(part.target), slot.omits ?? [])
    result.push({
      row,
      origin,
      positions: [
        ...positions,
        ...free.map(part => {
          // A documented supplemental position may hold several distinct devices. Keep a template
          // entry per device so each can supply its own defaults, without exposing the technical key.
          const { slot, bikePosition, position } = part.at
          const shared =
            bikePosition &&
            slotsFor(schema, row, part).find(item => item.multiple && item.key === slot && item.key === bikePosition)
          const unique = slot && !free.some(other => other !== part && other.at.slot === slot)
          return {
            slot: {
              key: unique ? slot : key(),
              componentType: part.typeKey,
              ...(shared && { multiple: true }),
              labels: shared
                ? (unique && shared.labels) || { de: part.name }
                : { de: isCrankArmSide(position) ? part.name : position || part.name },
            },
            rows: [part],
          }
        }),
      ],
    })
  }
  // A position the parts of an assembly already fill is not offered a second time on the equipment.
  for (const holder of result)
    holder.positions = holder.positions.filter(
      ({ slot, rows }) =>
        rows.length ||
        !holder.positions.some(other =>
          other.rows.some(assembly =>
            result
              .find(inner => targetKey(inner.row.target) === targetKey(assembly.target))
              ?.positions.some(inner => inner.rows.length && other.slot.projects?.[inner.slot.key] === slot.key),
          ),
        ),
    )
  return result
}

export interface ImportOptions {
  fields?: string[]
  measurements?: string[]
  tasks?: string[]
}
export type Choices = Record<string, ImportOptions>

/** The rules to copy: the chosen ones, before any choice those the position already brought along. */
export function chosenRules(kind: 'tasks' | 'measurements', slot: Slot | undefined, choice: ImportOptions | undefined) {
  return choice?.[kind] ?? (slot?.[kind] ?? []).map(item => item.key)
}

function capturedType(
  schema: EffectiveGearSchema,
  slot: Slot,
  rows: WorkshopRow[],
  nested: boolean,
  projected: boolean,
) {
  const row = rows[0]
  const type = schema.componentTypes?.find(item => item.key === row.typeKey)
  const same = rows.every(item => item.typeKey === row.typeKey)
  // Projected, mixed and hidden types keep the general type of the physical position.
  const general = projected || !same || type?.hidden || (!nested && slot.template)
  return general && slot.componentType !== row.typeKey
    ? slot.componentType
    : type?.hidden
      ? typeForNew(schema.componentTypes, type.parentKey ?? row.typeKey)
      : row.typeKey
}

function selectedDefaults(
  slot: Slot,
  source: Source | undefined,
  choice: ImportOptions | undefined,
  valid: ReturnType<typeof componentTypeAttributes>,
) {
  const pick = <T extends { key: string }>(kind: 'tasks' | 'measurements', rules: readonly T[]) => {
    const keys = chosenRules(kind, slot, choice)
    return rules.filter((rule, i) => keys.includes(rule.key) && rules.findIndex(r => r.key === rule.key) === i)
  }
  return {
    attributeDefaults: Object.fromEntries(
      (source?.fields ?? [])
        .filter(a => choice?.fields?.includes(a.key) && valid.some(field => field.key === a.key))
        .map(a => [a.key, source?.row.attributes?.[a.key]]),
    ),
    measurements: pick('measurements', [...(slot.measurements ?? []), ...(source?.defaults.measurements ?? [])]),
    tasks: pick('tasks', [...(slot.tasks ?? []), ...(source?.defaults.tasks ?? [])]),
  }
}

function combinedPositions(a: CapturedHolder | undefined, b: CapturedHolder) {
  const combined = new Map((a?.positions ?? []).map(item => [item.slot.key, item]))
  for (const item of b.positions) {
    const prior = combined.get(item.slot.key)
    combined.set(item.slot.key, prior ? { ...prior, rows: [...prior.rows, ...item.rows] } : item)
  }
  return [...combined.values()]
}

/** A shared arm slot can reference only one nested template. Include the meter positions
 * of both arms, even if only the second arm has a device. The capture UI still lists
 * the actual devices under their respective arms. */
function templateHolders(schema: EffectiveGearSchema, holders: readonly CapturedHolder[]) {
  const byRow = new Map(holders.map(holder => [holder.row, holder]))
  for (const { positions } of holders)
    for (const { slot, rows } of positions) {
      if (!slot.multiple || rows.length < 2 || bikeFamilyOf(schema, rows[0]) !== 'crank_arm') continue
      const [first, second] = rows
      const a = byRow.get(first)
      const b = byRow.get(second)
      if (!b) continue
      byRow.delete(second)
      byRow.set(first, { row: first, origin: a?.origin ?? b.origin, positions: combinedPositions(a, b) })
    }
  return [...byRow.values()]
}

/** A shared physical position can keep only one set of template defaults. */
export function hasConflictingDefaults(
  schema: EffectiveGearSchema,
  holders: readonly CapturedHolder[],
  items: readonly Source[],
  choices: Choices,
) {
  return templateHolders(schema, holders).some(({ positions }) => {
    const projected = new Set(positions.flatMap(({ slot }) => Object.values(slot.projects ?? {})))
    return positions.some(({ slot, rows }) => {
      if (rows.length < 2) return false
      const nested = holders.some(holder => holder.row === rows[0])
      const valid = componentTypeAttributes(
        schema,
        capturedType(schema, slot, rows, nested, projected.has(slot.key)),
        'all',
      )
      const defaults = rows.map(row => {
        const source = items.find(item => item.row === row)
        const values = selectedDefaults(slot, source, choices[targetKey(row.target)], valid)
        // Multi-choice values and selected rules are sets; their presentation order is not a conflict.
        for (const field of valid) {
          const value = values.attributeDefaults[field.key]
          if (field.valueType === 'multi_enum' && Array.isArray(value))
            values.attributeDefaults[field.key] = [...value].sort()
        }
        values.measurements.sort((a, b) => a.key.localeCompare(b.key))
        values.tasks.sort((a, b) => a.key.localeCompare(b.key))
        return values
      })
      return defaults.some(value => !deepEqual(value, defaults[0]))
    })
  })
}

export function fromInventory(
  schema: EffectiveGearSchema,
  root: WorkshopRow,
  items: readonly Source[],
  choices: Choices,
  rootTasks?: PartDefaults['tasks'],
) {
  const layout = capturedLayout(schema, root, items)
  if (hasConflictingDefaults(schema, layout, items, choices))
    throw new Error('Shared positions require matching template defaults')
  const holders = templateHolders(schema, layout)
  const templates = new Map<string, Template>()
  for (const { row, origin } of holders)
    templates.set(targetKey(row.target), {
      key: key(),
      labels: { de: row.name },
      gearType: row.target.kind === 'gear' ? typeForNew(schema.gearTypes, row.typeKey) : undefined,
      componentType: row.target.kind === 'part' ? typeForNew(schema.componentTypes, row.typeKey) : undefined,
      groups: origin?.groups,
      attributeKeys: origin?.attributeKeys,
      slots: [],
    })
  const top = templates.get(targetKey(root.target))
  if (top) top.tasks = rootTasks?.filter(t => choices[targetKey(root.target)]?.tasks?.includes(t.key))
  for (const { row: holder, positions } of holders) {
    const template = templates.get(targetKey(holder.target))
    if (!template) continue
    // A position that an assembly may fill keeps its general type, so both stay the same position.
    const projected = new Set(positions.flatMap(({ slot }) => Object.values(slot.projects ?? {})))
    for (const { slot, rows } of positions) {
      const [row] = rows
      if (!row) {
        template.slots.push(structuredClone(slot))
        continue
      }
      const source = items.find(item => item.row === row)
      const nested = templates.get(targetKey(row.target))
      const componentType = capturedType(schema, slot, rows, !!nested, projected.has(slot.key))
      const valid = componentTypeAttributes(schema, componentType, 'all')
      if (nested) nested.componentType = componentType
      template.slots.push({
        ...structuredClone(slot),
        componentType,
        template: nested?.key ?? slot.template,
        ...selectedDefaults(slot, source, choices[targetKey(row.target)], valid),
      })
    }
  }
  const byKey = new Map(Array.from(templates.values(), t => [t.key, t]))
  for (const t of templates.values()) {
    for (const s of t.slots) {
      if (s.alternative && !t.slots.some(x => x.key !== s.key && x.alternative === s.alternative)) delete s.alternative
      if (s.requiresClosed) s.requiresClosed = s.requiresClosed.filter(k => t.slots.some(x => x.key === k))
      const nested = s.template ? byKey.get(s.template) : undefined
      if (!nested) continue
      if (s.projects)
        s.projects = Object.fromEntries(
          Object.entries(s.projects).filter(([local, outer]) => {
            const child = nested.slots.find(slot => slot.key === local)
            const direct = t.slots.find(slot => slot.key === outer)
            return child && (!direct || direct.componentType === child.componentType)
          }),
        )
      // The new template of the assembly already leaves these positions out.
      delete s.omits
    }
  }
  return [...templates.values()]
}

export type FreeField = NonNullable<WorkshopIdentity['freeFields']>[number]
export function promote(own: PersonalCatalog, row: WorkshopRow, field: FreeField) {
  const id = key()
  const valueType = field.unitGroup ? 'unit_number' : typeof field.value
  const value = field.unitGroup ? { value: field.value, unit: field.unit } : field.value
  const fieldDefinition = {
    key: id,
    valueType,
    labelDe: field.label,
    labels: { de: field.label },
    unitGroup: field.unitGroup,
  }
  const kind = row.target.kind === 'gear' ? 'gearTypes' : 'componentTypes'
  const prior = overridesOf(own, kind)[row.typeKey]
  return {
    draft: patchOverride({ ...own, attributes: [...(own.attributes ?? []), fieldDefinition] }, kind, row.typeKey, {
      attributeKeys: [...(prior?.attributeKeys ?? []), id],
      attributeDefaults: { ...prior?.attributeDefaults, [id]: value },
    }),
    key: id,
  }
}
