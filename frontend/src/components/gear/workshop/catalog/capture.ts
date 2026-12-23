import type { PartDefaults } from '@/lib/generatedGearSchema'
import type { WorkshopIdentity, WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import { componentTypeAttributes, typeForNew } from '@/lib/gearSchemaHelpers'
import { defaultsFor, fittingSlots, isType, layoutOf, parentKey } from '../editor/catalog'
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
    const origin = layoutOf(schema, row) as Template | undefined
    const layout = (origin?.slots ?? []).filter(slot => !omitted.get(id)?.includes(slot.key))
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
        ...free.map(part => ({
          slot: {
            key:
              part.at.slot && !free.some(other => other !== part && other.at.slot === part.at.slot)
                ? part.at.slot
                : key(),
            componentType: part.typeKey,
            // The recorded name of the position, else the name of the part, keeps equal parts apart.
            labels: { de: part.at.position || part.name },
          },
          rows: [part],
        })),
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

export function fromInventory(
  schema: EffectiveGearSchema,
  root: WorkshopRow,
  items: readonly Source[],
  choices: Choices,
  rootTasks?: PartDefaults['tasks'],
) {
  const holders = capturedLayout(schema, root, items)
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
      const type = schema.componentTypes?.find(item => item.key === row.typeKey)
      const same = rows.every(item => item.typeKey === row.typeKey)
      // A type that is no longer offered, such as a front tire, gives way to the general type of the position.
      const nested = templates.get(targetKey(row.target))
      const general = projected.has(slot.key) || !same || type?.hidden || (!nested && slot.template)
      const componentType =
        general && slot.componentType !== row.typeKey
          ? slot.componentType
          : type?.hidden
            ? typeForNew(schema.componentTypes, type.parentKey ?? row.typeKey)
            : row.typeKey
      const valid = componentTypeAttributes(schema, componentType, 'all')
      const settings = choices[targetKey(row.target)]
      if (nested) nested.componentType = componentType
      const pick = <T extends { key: string }>(kind: 'tasks' | 'measurements', rules: readonly T[]) => {
        const keys = chosenRules(kind, slot, settings)
        return rules.filter((rule, i) => keys.includes(rule.key) && rules.findIndex(r => r.key === rule.key) === i)
      }
      template.slots.push({
        ...structuredClone(slot),
        componentType,
        template: nested?.key ?? slot.template,
        attributeDefaults: Object.fromEntries(
          (source?.fields ?? [])
            .filter(a => settings?.fields?.includes(a.key) && valid.some(field => field.key === a.key))
            .map(a => [a.key, row.attributes?.[a.key]]),
        ),
        measurements: pick('measurements', [...(slot.measurements ?? []), ...(source?.defaults.measurements ?? [])]),
        tasks: pick('tasks', [...(slot.tasks ?? []), ...(source?.defaults.tasks ?? [])]),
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
