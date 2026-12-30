import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import {
  componentTypeAttributes,
  gearTypeAttributes,
  holdsParts,
  optionSetOptions,
  validUnitNumber,
} from '@/lib/gearSchemaHelpers'
import type { Attribute, LocalizedString, MeasurementDefault, TaskDefault } from '@/lib/generatedGearSchema'
import { allowsTemplatePart } from '../editor/catalog'
import { validCareCondition } from '../maintenance/condition'
import { defaultsForType } from './defaults'
import { kinds, mergeDraft, system, type Slot, type Template } from './model'

export interface Problem {
  code:
    | 'reference'
    | 'cycle'
    | 'key'
    | 'name'
    | 'position'
    | 'condition'
    | 'unit'
    | 'quantity'
    | 'target'
    | 'task'
    | 'closure'
    | 'alternative'
    | 'defaults'
    | 'nesting'
    | 'options'
    | 'rotation'
  /** The type, template, position, field or option list to correct. */
  key: string
  /** The field, type or template it is about. */
  ref?: string
}
type Report = (code: Problem['code'], key: string, ref?: string) => void
function validName(labels: LocalizedString | undefined, labelDe?: string) {
  const names = Object.values(labels ?? {})
  return names.length ? names.every(s => s.trim()) : !!labelDe?.trim()
}
function entries<T extends { key: string }>(values: T[] | undefined, base: { key: string }[], error: Report) {
  const keys = new Set(base.map(r => r.key))
  for (const item of values ?? []) {
    if (!/^personal\.[a-z0-9][a-z0-9_-]*(\.[a-z0-9][a-z0-9_-]*)*$/.test(item.key) || keys.has(item.key))
      error('key', item.key)
    keys.add(item.key)
  }
}
function cycles(graph: Map<string, string[]>, error: Report) {
  const visited = new Set<string>()
  const checking = new Set<string>()
  function walk(k: string) {
    if (checking.has(k)) {
      error('cycle', k)
      return
    }
    if (visited.has(k)) return
    checking.add(k)
    for (const ref of graph.get(k) ?? []) {
      if (!graph.has(ref)) error('reference', k, ref)
      else walk(ref)
    }
    checking.delete(k)
    visited.add(k)
  }
  for (const k of graph.keys()) walk(k)
}
function rules(
  schema: EffectiveGearSchema,
  owner: string,
  value: { measurements?: MeasurementDefault[]; tasks?: TaskDefault[] },
  error: Report,
) {
  const measurements = new Set<string>()
  for (const m of value.measurements ?? []) {
    if (!validName(m.labels) || measurements.has(m.key)) error('name', owner)
    if (!schema.unitGroups?.find(u => u.key === m.unitGroup)?.allowedUnits.includes(m.unit)) error('unit', owner)
    measurements.add(m.key)
  }
  const tasks = new Set<string>()
  for (const task of value.tasks ?? []) {
    const limits = new Set<string>()
    const warning = task.warningPercent
    if (
      !validName(task.labels) ||
      tasks.has(task.key) ||
      !task.conditions?.length ||
      (warning != null && (warning < 0 || warning >= 100))
    )
      error('task', owner)
    for (const c of task.conditions ?? []) {
      if (!c.metric || limits.has(c.metric) || c.lead === 0 || !validCareCondition(c)) error('task', owner)
      limits.add(c.metric)
    }
    tasks.add(task.key)
  }
}
function defaults(
  schema: EffectiveGearSchema,
  fields: Attribute[],
  values: Record<string, unknown> | undefined,
  key: string,
  error: Report,
) {
  for (const [name, value] of Object.entries(values ?? {})) {
    const field = fields.find(f => f.key === name)
    if (!field || name === 'serial_number' || value == null) {
      error('defaults', key, name)
      continue
    }
    if (field.valueType === 'enum' && !optionSetOptions(schema, field.optionSetKey).some(o => o.key === value))
      error('defaults', key, name)
    if (field.valueType === 'multi_enum') {
      const options = optionSetOptions(schema, field.optionSetKey)
      if (
        !Array.isArray(value) ||
        new Set(value).size !== value.length ||
        value.some(v => !options.some(o => o.key === v))
      )
        error('defaults', key, name)
    }
    if (field.valueType === 'unit_number') {
      if (!validUnitNumber(field, value)) error('unit', key, name)
    } else if (['number', 'boolean', 'string'].includes(field.valueType) && typeof value !== field.valueType)
      error('defaults', key, name)
  }
}
function slotConditions(
  schema: EffectiveGearSchema,
  t: Template,
  s: Slot,
  speedAttribute: string | undefined,
  error: Report,
) {
  const seen = new Set<string>()
  for (const c of s.when ?? []) {
    const a = schema.attributes.find(a => a.key === c.ref)
    const options = optionSetOptions(schema, a?.optionSetKey)
    const values = [...(c.values ?? []), ...(c.optionalValues ?? [])]
    if (
      !t.attributeKeys?.includes(c.ref) ||
      !c.values?.length ||
      seen.has(c.ref) ||
      values.length !== new Set(values).size ||
      values.some(v => !options.some(o => o.key === v))
    )
      error('condition', s.key, c.ref)
    seen.add(c.ref)
  }
  if (
    s.speedAttribute &&
    (!speedAttribute ||
      !t.attributeKeys?.includes(s.speedAttribute) ||
      schema.attributes.find(f => f.key === s.speedAttribute)?.valueType !== 'number')
  )
    error('condition', s.key, s.speedAttribute)
}

function slotClosure(schema: EffectiveGearSchema, t: Template, s: Slot, fill: boolean, error: Report) {
  const slots = t.slots ?? []
  if (fill) {
    if (
      !t.componentType ||
      s.multiple ||
      !s.requiresClosed?.length ||
      s.requiresClosed.some(
        k =>
          !slots.some(
            other =>
              other.key === k &&
              other.key !== s.key &&
              (!s.alternative || s.alternative !== other.alternative) &&
              defaultsForType(schema, other.componentType).behavior !== 'fill',
          ),
      )
    )
      error('closure', s.key)
  } else if (s.requiresClosed?.length) error('closure', s.key)
}

function slotProjections(schema: EffectiveGearSchema, t: Template, s: Slot, projects: Set<string>, error: Report) {
  const slots = t.slots ?? []
  const child = schema.templates?.find(n => n.key === s.template)
  if (s.template && child?.componentType !== s.componentType) error('nesting', s.key)
  for (const [key, value] of Object.entries(s.projects ?? {})) {
    const local = child?.slots?.find(u => u.key === key)
    const direct = slots.find(u => u.key === value)
    if (
      !local ||
      !value ||
      projects.has(value) ||
      (direct && (direct.componentType !== local.componentType || !!direct.multiple !== !!local.multiple))
    )
      error('nesting', s.key)
    projects.add(value)
  }
}

function validateSlot(schema: EffectiveGearSchema, t: Template, s: Slot, projects: Set<string>, error: Report) {
  const part = schema.componentTypes?.find(c => c.key === s.componentType)
  if (!part) error('reference', s.key, s.componentType)
  else if (!allowsTemplatePart(schema, t, s.componentType)) error('target', t.key, s.componentType)
  const behavior = defaultsForType(schema, s.componentType)
  const fields = componentTypeAttributes(schema, s.componentType, 'all')
  defaults(schema, fields, s.attributeDefaults, s.key, error)
  rules(schema, s.key, s, error)
  slotConditions(schema, t, s, behavior.speedAttribute, error)
  slotClosure(schema, t, s, behavior.behavior === 'fill', error)
  slotProjections(schema, t, s, projects, error)
}

function template(schema: EffectiveGearSchema, t: Template, error: Report) {
  const ids = new Set<string>(),
    alternatives = new Map<string, number>(),
    projects = new Set<string>()
  const slots = t.slots ?? []
  const root = t.gearType && schema.gearTypes.find(g => g.key === t.gearType)
  if (
    !!t.gearType === !!t.componentType ||
    (t.gearType && (!root || !holdsParts(root.defaultAssignmentRoleKey))) ||
    (t.componentType &&
      (!schema.componentTypes?.some(p => p.key === t.componentType) ||
        defaultsForType(schema, t.componentType).behavior === 'fill'))
  )
    error('target', t.key)
  if (Object.values(t.groups ?? {}).some(g => !validName(g))) error('name', t.key)
  rules(schema, t.key, t, error)
  for (const s of slots) {
    if (!s.key || ids.has(s.key) || (s.labels && !validName(s.labels)) || (s.group && !t.groups?.[s.group]))
      error('position', s.key)
    ids.add(s.key)
    if (s.alternative) alternatives.set(s.alternative, (alternatives.get(s.alternative) ?? 0) + 1)
    validateSlot(schema, t, s, projects, error)
  }
  for (const count of alternatives.values()) if (count < 2) error('alternative', t.key)
}

function attributeReferences(schema: EffectiveGearSchema, key: string, keys: string[] | undefined, error: Report) {
  for (const field of keys ?? []) if (!schema.attributes.some(a => a.key === field)) error('reference', key, field)
}

function validateEntries(
  snapshot: EffectiveGearSchema,
  schema: EffectiveGearSchema,
  draft: PersonalCatalog,
  error: Report,
) {
  for (const kind of kinds) {
    const base = system<{ key: string }>(snapshot[kind], snapshot.personal?.[kind])
    entries<{ key: string }>(draft[kind], base, error)
    for (const item of draft[kind] ?? []) {
      if (!validName(item.labels, 'labelDe' in item ? item.labelDe : undefined)) error('name', item.key)
      if ('attributeKeys' in item) attributeReferences(schema, item.key, item.attributeKeys, error)
    }
  }
}

function validateOptions(
  snapshot: EffectiveGearSchema,
  schema: EffectiveGearSchema,
  draft: PersonalCatalog,
  error: Report,
) {
  entries(draft.optionSets, system(snapshot.optionSets, snapshot.personal?.optionSets), error)
  for (const key of Object.keys(draft.optionValues ?? {}))
    if (!schema.optionSets.some(o => o.key === key)) error('reference', key)
  for (const set of schema.optionSets) {
    const own = draft.optionSets?.find(s => s.key === set.key)
    const base = own ? [] : system(optionSetOptions(snapshot, set.key), snapshot.personal?.optionValues?.[set.key])
    const custom = [...(own?.options ?? []), ...(draft.optionValues?.[set.key] ?? [])]
    entries(custom, base, error)
    if (custom.some(o => !validName(o.labels, o.labelDe))) error('name', set.key)
  }
}

function visibilityDependency(schema: EffectiveGearSchema, a: Attribute, error: Report) {
  const when = a.showWhen
  if (when) {
    const dependency = schema.attributes.find(f => f.key === when.field)
    if (
      !dependency ||
      a.key === when.field ||
      (dependency.valueType === 'enum' &&
        !optionSetOptions(schema, dependency.optionSetKey).some(o => o.key === when.value))
    )
      error('reference', a.key, when.field)
    for (const c of schema.componentTypes ?? [])
      if (
        c.attributeKeys?.includes(a.key) &&
        !componentTypeAttributes(schema, c.key, 'all').some(f => f.key === when.field)
      )
        error('reference', c.key, when.field)
    for (const g of schema.gearTypes)
      if (g.attributeKeys?.includes(a.key) && !gearTypeAttributes(schema, g.key, 'all').some(f => f.key === when.field))
        error('reference', g.key, when.field)
  }
}

function validateAttributes(schema: EffectiveGearSchema, draft: PersonalCatalog, error: Report) {
  for (const a of draft.attributes ?? []) {
    visibilityDependency(schema, a, error)
    if (
      (a.valueType === 'object' || a.valueType === 'geometry') &&
      a.subfields?.some(f => f.showWhen && !a.subfields?.some(s => s.key === f.showWhen?.field))
    )
      error('reference', a.key)
    if (a.valueType.includes('enum') && !optionSetOptions(schema, a.optionSetKey).length) error('options', a.key)
    if (
      a.valueType === 'unit_number' &&
      !schema.unitGroups?.some(
        g => g.key === a.unitGroup && a.allowedUnits?.every(u => g.allowedUnits.includes(u)) !== false,
      )
    )
      error('unit', a.key)
  }
}

function validateGear(schema: EffectiveGearSchema, draft: PersonalCatalog, error: Report) {
  for (const [key, v] of Object.entries(draft.gearOverrides ?? {})) {
    if (!schema.gearTypes.some(g => g.key === key)) error('reference', key)
    attributeReferences(schema, key, v.attributeKeys, error)
    defaults(schema, gearTypeAttributes(schema, key, 'all'), v.attributeDefaults, key, error)
  }
  for (const g of draft.gearTypes ?? []) {
    if (!g.parentKey && (!g.scope || !g.defaultAssignmentRoleKey)) error('target', g.key)
  }
}

function validateComponents(schema: EffectiveGearSchema, draft: PersonalCatalog, error: Report) {
  for (const key of new Set([
    ...Object.keys(draft.componentOverrides ?? {}),
    ...(draft.componentTypes ?? []).map(t => t.key),
  ])) {
    const v = draft.componentOverrides?.[key]
    if (!schema.componentTypes?.some(c => c.key === key)) error('reference', key)
    attributeReferences(schema, key, v?.attributeKeys, error)
    const fields = componentTypeAttributes(schema, key, 'all')
    defaults(schema, fields, v?.attributeDefaults, key, error)
    const p = defaultsForType(schema, key)
    const quantity = fields.find(a => a.key === p.quantityAttribute)
    if (
      (p.behavior === 'set' && quantity?.valueType !== 'number') ||
      (p.behavior === 'fill' && (quantity?.valueType !== 'unit_number' || quantity.unitGroup !== 'volume')) ||
      (p.behavior === 'reusable' && p.quantityAttribute)
    )
      error('quantity', key, p.quantityAttribute)
    if (p.speedAttribute && !fields.some(f => f.key === p.speedAttribute && f.valueType === 'number'))
      error('reference', key, p.speedAttribute)
    if (
      p.rotationMeasurement &&
      (p.behavior !== 'reusable' ||
        !p.speedAttribute ||
        !p.measurements?.some(m => m.key === p.rotationMeasurement && m.unit === '%' && m.direction === 'increasing'))
    )
      error('rotation', key)
    if (p.synonyms?.some(s => !validName(s))) error('name', key)
    if (
      p.sourceGearType &&
      p.behavior === 'fill' &&
      !schema.gearTypes.some(g => g.key === p.sourceGearType && g.defaultAssignmentRoleKey === 'consumable')
    )
      error('reference', key, p.sourceGearType)
    rules(schema, key, p, error)
  }
}

export function validate(snapshot: EffectiveGearSchema, draft: PersonalCatalog) {
  const errors: Problem[] = []
  const error: Report = (code, key, ref) => {
    if (!errors.some(p => p.code === code && p.key === key && p.ref === ref)) errors.push({ code, key, ref })
  }
  const schema = mergeDraft(snapshot, draft)
  validateEntries(snapshot, schema, draft, error)
  validateOptions(snapshot, schema, draft, error)
  validateAttributes(schema, draft, error)
  cycles(new Map(schema.componentTypes?.map(c => [c.key, c.parentKey ? [c.parentKey] : []])), error)
  cycles(new Map(schema.gearTypes.map(g => [g.key, g.parentKey ? [g.parentKey] : []])), error)
  cycles(
    new Map(schema.templates?.map(t => [t.key, (t.slots ?? []).flatMap(s => (s.template ? [s.template] : []))])),
    error,
  )
  validateGear(schema, draft, error)
  validateComponents(schema, draft, error)
  for (const t of draft.templates ?? []) template(schema, t, error)
  return errors
}
