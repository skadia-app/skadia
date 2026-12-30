import { additionalSlots, bikeFamily, meterSide, type BikeFamily } from './bikePositions'
import type { TFunction } from 'i18next'
import { defaultsForType as partDefaults } from '../catalog/defaults'
import type { WorkshopIdentity, WorkshopIdentityInput, WorkshopRow, WorkshopTarget } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import {
  componentTypeAttributes,
  gearSchemaLabel,
  gearTypeAppliesToTarget,
  gearTypeAttributes,
  isPersonalKey,
  isRemovedType,
  offered,
  schemaAttributeDefaults,
  componentTypeMap,
  typeAncestry,
  typeForNew,
  typePathNames,
  typesByKey,
  holdsParts,
} from '@/lib/gearSchemaHelpers'
import type { SupportedLanguage } from '@/i18n/languages'
import { localizeString } from '@/i18n/localizedString'
import type { Attribute, ComponentType, GearType, WorkshopSlot, WorkshopTemplate } from '@/lib/generatedGearSchema'
import { isIdentityCodeKey } from '../identityCodes'
import { usable, holderOf, lookup, targetKey } from '../rows'
import { comparePartGroups, partGroup, partGroupNamer } from '../partGroups'

/** The key of a type, known or not, followed by those of the types above it. */
export function path(types: readonly { key: string; parentKey?: string }[] | undefined, key: string) {
  if (!key) return []
  return [key, ...typeAncestry(typesByKey(types), key).flatMap((type, index) => (index ? type.key : []))]
}

/** The names of the types above a type, from the top; empty for a top type. */
export function parentPath(
  types: readonly (Parameters<typeof gearSchemaLabel>[0] & { key: string; parentKey?: string })[] | undefined,
  key: string,
  language: SupportedLanguage,
) {
  // A type may have the name of the one above it, so the type itself stays out of the names to merge.
  return typePathNames(typeAncestry(typesByKey(types), key).slice(1).reverse(), language).join(' / ')
}

export { partDefaults }

/**
 * Part types to choose from, by sport and subject group, with their synonyms and the types above them. A hidden subtype,
 * such as a front tire, is found through the type it specializes; the type already chosen stays available.
 */
export function partTypeOptions(
  schema: EffectiveGearSchema,
  language: SupportedLanguage,
  t: TFunction,
  chosen?: string,
) {
  const all = schema.componentTypes ?? []
  const byKey = componentTypeMap(schema)
  const types = offered(all, chosen).map(type => ({ type, group: partGroup(byKey, type.key) }))
  const groupName = partGroupNamer(
    types.map(({ group }) => group),
    { t, language, fallback: t('workshop.catalog.otherTypes') },
  )
  return types
    .map(({ type, group }) => {
      const names = [
        gearSchemaLabel(type, language),
        ...(partDefaults(schema, type.key).synonyms ?? []).map(synonym => localizeString(synonym, language)),
        ...all
          .filter(item => item.hidden && !isRemovedType(item) && item.parentKey === type.key && item.key !== chosen)
          .map(item => gearSchemaLabel(item, language)),
      ]
      const displayLabel = [...new Set(names)].join(' · ')
      return {
        ...type,
        displayLabel,
        partGroup: group,
        heading: groupName(group),
        detail: parentPath(all, type.key, language),
      }
    })
    .sort(
      (a, b) => comparePartGroups(a.partGroup, b.partGroup) || a.displayLabel.localeCompare(b.displayLabel, language),
    )
}

/** A part type, or a part whose recorded definition says what it counts as. */
export type TypedPart = Pick<WorkshopRow, 'typeKey' | 'identity' | 'definition'>

/** The definition recorded with a part or equipment. */
export function definitionOf(row: Pick<WorkshopRow, 'identity' | 'definition'>) {
  return row.identity?.definition ?? row.definition
}

export function defaultsFor(schema: EffectiveGearSchema, row: TypedPart) {
  return definitionOf(row)?.defaults ?? partDefaults(schema, row.typeKey)
}

/**
 * Whether a part is of a type or one of its subtypes. The type path recorded
 * with the part decides; the catalog's only applies to a part without one.
 */
export function isType(schema: EffectiveGearSchema, part: TypedPart, typeKey: string) {
  if (part.typeKey === typeKey) return true
  return (definitionOf(part)?.typePath ?? path(schema.componentTypes, part.typeKey)).includes(typeKey)
}

/**
 * Where a part goes by default when it leaves its place without moving on:
 * wear parts that are rarely refitted, such as rim tape, are discarded,
 * everything else is stored. Storing always stays possible. A suggestion,
 * not history: it follows the current catalog rather than the defaults
 * frozen with the part.
 */
export function removalDisposition(schema: EffectiveGearSchema, row: WorkshopRow | undefined): 'store' | 'retire' {
  if (!row) return 'store'
  return partDefaults(schema, row.typeKey).removalDefault === 'retire' ? 'retire' : 'store'
}

export function templatesFor(schema: EffectiveGearSchema, typeKey: string) {
  const keys = path(schema.componentTypes, typeKey)
  return (schema.templates ?? []).filter(t => t.componentType && keys.includes(t.componentType))
}

/**
 * The catalog for changing an item to a type and template. It holds the template, fields and options the item was
 * recorded with where the account has since deleted them or assigned them elsewhere, so the item's details stay
 * editable. Its type stays in the account's catalog as a hidden one.
 */
export function withRecorded(
  schema: EffectiveGearSchema,
  row: Pick<WorkshopRow, 'target' | 'identity' | 'definition'> | undefined,
  input: Pick<WorkshopIdentityInput, 'typeKey' | 'templateKey'>,
): EffectiveGearSchema {
  if (!row) return schema
  const recorded = withRecordedFields(withRecordedTemplate(schema, row, input.typeKey), row, input)
  return withTemplateFields(recorded, row.target.kind, input)
}

type Recorded = Pick<WorkshopRow, 'target' | 'identity' | 'definition'>

function withRecordedTemplate(schema: EffectiveGearSchema, row: Recorded, typeKey: string): EffectiveGearSchema {
  const recorded = definitionOf(row)?.template
  if (!recorded) return schema
  const applies = ({ gearType, componentType }: Pick<WorkshopTemplate, 'gearType' | 'componentType'>) =>
    row.target.kind === 'gear'
      ? !!gearType && gearTypeAppliesToTarget(schema, gearType, typeKey)
      : !!componentType && path(schema.componentTypes, typeKey).includes(componentType)
  const current = schema.templates?.find(template => template.key === recorded.key)
  if ((current && applies(current)) || !applies(recorded)) return schema
  return {
    ...schema,
    templates: [...(schema.templates ?? []).filter(template => template !== current), recorded],
  }
}

/** Another type does not take the fields over, and those of a template stay only together with it. */
function withRecordedFields(
  schema: EffectiveGearSchema,
  { target, identity }: Recorded,
  { typeKey, templateKey }: Pick<WorkshopIdentityInput, 'typeKey' | 'templateKey'>,
): EffectiveGearSchema {
  if (!identity || identity.typeKey !== typeKey) return schema
  const { template } = identity.definition
  const types = target.kind === 'gear' ? schema.gearTypes : schema.componentTypes
  const offered = new Set([
    ...typeAncestry(typesByKey<GearType | ComponentType>(types), typeKey).flatMap(type => type.attributeKeys ?? []),
    ...(schema.templates?.find(item => item.key === templateKey)?.attributeKeys ?? []),
  ])
  const known = new Set(schema.attributes.map(field => field.key))
  const recorded = Object.values(identity.fields ?? {}).filter(
    ({ key }) =>
      identity.attributes?.[key] != null &&
      !isIdentityCodeKey(key) &&
      key !== 'serial_number' &&
      (template?.key === templateKey || !template?.attributeKeys?.includes(key)),
  )
  const missing = recorded.filter(({ key }) => !offered.has(key) || !known.has(key))
  const optionSets = withRecordedOptions(schema, identity, recorded)
  if (!missing.length) return optionSets === schema.optionSets ? schema : { ...schema, optionSets }
  const extended = <T extends GearType | ComponentType>(type: T): T =>
    type.key === typeKey
      ? { ...type, attributeKeys: [...(type.attributeKeys ?? []), ...missing.map(field => field.key)] }
      : type
  return {
    ...schema,
    optionSets,
    attributes: [...schema.attributes, ...missing.filter(field => !known.has(field.key))],
    gearTypes: target.kind === 'gear' ? schema.gearTypes.map(extended) : schema.gearTypes,
    componentTypes: target.kind === 'gear' ? schema.componentTypes : schema.componentTypes?.map(extended),
  }
}

/** The option lists with the deleted options that the item's own values name. */
function withRecordedOptions(
  schema: EffectiveGearSchema,
  identity: WorkshopIdentity,
  fields: readonly Attribute[],
): EffectiveGearSchema['optionSets'] {
  let sets = schema.optionSets
  const visit = (field: Attribute, value: unknown) => {
    for (const sub of field.subfields ?? []) {
      const entries = Array.isArray(value) ? value : [value]
      for (const entry of entries) visit(sub, (entry as Record<string, unknown> | null)?.[sub.key])
    }
    const key = field.optionSetKey
    if (!key) return
    const values: unknown[] = Array.isArray(value) ? value : [value]
    const current = sets.find(set => set.key === key)
    const options = identity.optionSets?.[key]?.options?.filter(
      option => values.includes(option.key) && !current?.options?.some(known => known.key === option.key),
    )
    if (!options?.length) return
    const set = { key, options: [...(current?.options ?? []), ...options] }
    sets = current ? sets.map(item => (item === current ? set : item)) : [...sets, set]
  }
  for (const field of fields) visit(field, identity.attributes?.[field.key])
  return sets
}

/**
 * The template a new part of this type starts with, if the choice is clear. Templates the account added are further
 * choices and do not make the shared one ambiguous.
 */
function defaultTemplate(templates: ReturnType<typeof templatesFor>, typeKey: string) {
  const shared = templates.filter(t => !isPersonalKey(t.key))
  const choices = shared.length ? shared : templates
  return choices.find(t => t.key === typeKey)?.key ?? (choices.length === 1 ? choices[0].key : undefined)
}

/** What the catalog fills in for a new part of this type. */
export function typeDefaults(schema: EffectiveGearSchema, typeKey: string) {
  return schemaAttributeDefaults(schema.componentTypes ?? [], typeKey, schema.componentAttributeDefaults)
}

/** What a new part of this type starts with. */
export function withType(schema: EffectiveGearSchema, wanted: string): WorkshopIdentityInput {
  const typeKey = typeForNew(schema.componentTypes, wanted)
  return {
    typeKey,
    name: '',
    condition: 'new',
    templateKey: defaultTemplate(offered(templatesFor(schema, typeKey)), typeKey),
    attributes: typeDefaults(schema, typeKey),
  }
}

/** The serial number has one place in an identity; a record may still carry it among its attributes. */
export function withSerial(input: WorkshopIdentityInput): WorkshopIdentityInput {
  if (!input.attributes || !('serial_number' in input.attributes)) return input
  const { serial_number: recorded, ...attributes } = input.attributes
  const serial = typeof recorded === 'string' ? recorded.trim() : ''
  return { ...input, attributes, serialNumber: input.serialNumber || serial || undefined }
}

// The journal accepts user fields only. Sending the server's frozen definitions
// back as editable metadata would either fail or erase historical attributes.
export function metadata(row: WorkshopRow): WorkshopIdentityInput {
  const { name, typeKey, brand, model, attributes } = row
  if (!row.identity) return withSerial({ name, typeKey, brand, model, attributes })
  const {
    definition: _,
    fields: _fields,
    optionSets: _options,
    unitGroups: _units,
    labels: _labels,
    labelDe: _de,
    approveProposal: _approve,
    ...input
  } = row.identity
  return withSerial(input)
}

/** What a renewed fill starts as: usually the same product again, with a condition and details of its own. */
export function renewedIdentity(schema: EffectiveGearSchema, row: WorkshopRow): WorkshopIdentityInput {
  const { name, brand, model } = metadata(row)
  return { ...withType(schema, row.typeKey), name, brand, model }
}

/** The catalog in which the type of an item also offers the fields of the template the item is set up with. */
function withTemplateFields(
  schema: EffectiveGearSchema,
  kind: WorkshopTarget['kind'],
  { typeKey, templateKey }: Pick<WorkshopIdentityInput, 'typeKey' | 'templateKey'>,
): EffectiveGearSchema {
  const template = schema.templates?.find(item => item.key === templateKey)
  const extras = template?.attributeKeys
  if (!template || !extras?.length) return schema
  const extended = <T extends GearType | ComponentType>(type: T): T =>
    type.key === typeKey ? { ...type, attributeKeys: [...new Set([...(type.attributeKeys ?? []), ...extras])] } : type
  if (kind !== 'gear') return { ...schema, componentTypes: schema.componentTypes?.map(extended) }
  // Another type of equipment does not keep the template.
  return template.gearType && gearTypeAppliesToTarget(schema, template.gearType, typeKey)
    ? { ...schema, gearTypes: schema.gearTypes.map(extended) }
    : schema
}

/** The technical fields of equipment or a part: those of its type and of its template. */
export function technicalFields(
  schema: EffectiveGearSchema,
  input: Pick<WorkshopIdentityInput, 'typeKey' | 'templateKey' | 'attributes'>,
  kind: WorkshopTarget['kind'] = 'part',
) {
  const attributesOf = kind === 'gear' ? gearTypeAttributes : componentTypeAttributes
  return attributesOf(withTemplateFields(schema, kind, input), input.typeKey, input.attributes).filter(
    field => field.key !== 'serial_number' && !isIdentityCodeKey(field.key),
  )
}

export function parentKey(row: WorkshopRow) {
  const holder = holderOf(row.at)
  return holder ? targetKey(holder) : ''
}

/** The conditions of a position that the equipment's or assembly's configuration contradicts. */
export function contradicted(slot: Pick<WorkshopSlot, 'when'>, values: Readonly<Record<string, unknown>>) {
  return (slot.when ?? []).filter(c => {
    const value = values[c.ref]
    return typeof value === 'string' && value !== '' && !c.values.includes(value) && !c.optionalValues?.includes(value)
  })
}

/** Whether a configuration offers a position, leaves it open or excludes it. */
export function slotAvailability(slot: Pick<WorkshopSlot, 'when'>, values: Readonly<Record<string, unknown>>) {
  if (contradicted(slot, values).length) return 'excluded'
  const decided = (slot.when ?? []).every(c => {
    const value = values[c.ref]
    return typeof value === 'string' && value !== '' && !c.optionalValues?.includes(value)
  })
  return decided ? 'offered' : 'optional'
}

/** Whether the position depends on a setting that is still open, e.g. a shock while the frame design is unknown. */
export function awaitsSetting(slot: Pick<WorkshopSlot, 'when'>, values: Readonly<Record<string, unknown>>) {
  return !!slot.when?.some(condition => !values[condition.ref])
}

/** The configuration of equipment or an assembly that decides which positions it has. */
export function configuration(row: Pick<WorkshopRow, 'attributes' | 'identity' | 'definition'>) {
  return { ...row.attributes, ...definitionOf(row)?.options }
}

export function excluded(parent: WorkshopRow, slot: Pick<WorkshopSlot, 'when'>) {
  return slotAvailability(slot, configuration(parent)) === 'excluded'
}

/** Positions of a layout that a part fits, e.g. both wheel positions of a bike for a wheel. */
export function fittingSlots<S extends { componentType: string }>(
  schema: EffectiveGearSchema,
  template: { slots?: readonly S[] } | undefined,
  part: TypedPart,
): S[] {
  return template?.slots?.filter(s => isType(schema, part, s.componentType)) ?? []
}

export function bikeFamilyOf(schema: EffectiveGearSchema, part: TypedPart) {
  return bikeFamily([part.typeKey, ...(definitionOf(part)?.typePath ?? path(schema.componentTypes, part.typeKey))])
}

/** A personal slot can rename a place but cannot change the required carrier. */
export function allowsTemplatePart(
  schema: EffectiveGearSchema,
  template: Pick<WorkshopTemplate, 'gearType' | 'componentType'>,
  typeKey: string,
  holder?: WorkshopRow,
) {
  return allowsBikeFamily(schema, template, bikeFamilyOf(schema, { typeKey }), holder)
}

function allowsBikeFamily(
  schema: EffectiveGearSchema,
  template: Pick<WorkshopTemplate, 'gearType' | 'componentType'>,
  family: BikeFamily | undefined,
  holder?: WorkshopRow,
) {
  if (family !== 'crank_arm' && family !== 'handlebar_remote') return true
  const isPart = holder ? holder.target.kind === 'part' : !template.gearType
  const carrier = holder ?? { typeKey: template.componentType ?? '' }
  if (family === 'crank_arm') return isPart && bikeFamilyOf(schema, carrier) === 'crank_arms'
  if (isPart) return isType(schema, carrier, 'bike.handlebar')
  return allowsRemoteOnGear(schema, holder?.typeKey ?? template.gearType ?? '', holder)
}

function allowsRemoteOnGear(schema: EffectiveGearSchema, typeKey: string, holder?: WorkshopRow) {
  const recorded = holder && definitionOf(holder)
  const gear = schema.gearTypes.find(type => type.key === typeKey)
  return (
    (typeKey === 'bike' || (recorded?.typePath ?? path(schema.gearTypes, typeKey)).includes('bike')) &&
    (recorded?.scope ?? holder?.scope ?? gear?.scope) === 'bike' &&
    holdsParts(recorded?.role ?? gear?.defaultAssignmentRoleKey)
  )
}

export function fitsAdditionalSlot(family: BikeFamily | undefined, slot: WorkshopSlot) {
  return !!family && slot.componentType === 'bike.' + family
}

/** Positions the outer layout rules out where this holder is mounted. */
function omittedSlots(row: WorkshopRow, outer: WorkshopRow | undefined) {
  return outer && definitionOf(outer)?.template?.slots?.find(slot => slot.key === row.at.slot)?.omits
}

/** Positions of the recorded layout that a part fits, including those the configuration excludes. */
export function slotsFor(schema: EffectiveGearSchema, parent: WorkshopRow | undefined, part: TypedPart) {
  const layout = parent && definitionOf(parent)?.template
  const family = bikeFamilyOf(schema, part)
  if (family && !allowsBikeFamily(schema, layout ?? {}, family, parent)) return []
  if (family && !(layout && isPersonalKey(layout.key)))
    return additionalSlots(parent, layout?.key).filter(slot => fitsAdditionalSlot(family, slot))
  return fittingSlots(schema, layout, part)
}

export function crankCarrier(schema: EffectiveGearSchema, row: WorkshopRow) {
  if (row.target.kind !== 'part') return false
  const family = bikeFamilyOf(schema, row)
  return family === 'crank_arms' || family === 'crank_arm'
}

/** A meter is displayed on its arm's side without claiming that position itself. */
export function displayMount(
  schema: EffectiveGearSchema,
  row: WorkshopRow,
  location: WorkshopRow['at'],
  parent: WorkshopRow | undefined,
  historical: boolean,
) {
  const meter = isType(schema, row, 'bike.power_meter')
  const side = meter ? meterSide(location, historical ? parent?.at : parent?.today) : undefined
  return { meter, mount: side ? { ...location, bikePosition: side } : location }
}

function crankMeterSlots(schema: EffectiveGearSchema, holder: WorkshopRow, part: TypedPart) {
  if (crankCarrier(schema, holder) && isType(schema, part, 'bike.power_meter')) return slotsFor(schema, holder, part)
}

/** A meter may use a bare crank or arm. A recorded meter slot, even an excluded one, takes precedence. */
export function freeCrankMeter(schema: EffectiveGearSchema, holder: WorkshopRow, part: TypedPart) {
  return crankMeterSlots(schema, holder, part)?.length === 0
}

/** The recorded layout of equipment or a part, else the one the catalog knows for its type. */
export function layoutOf(
  schema: EffectiveGearSchema,
  row: Pick<WorkshopRow, 'target' | 'identity' | 'definition'> & { typeKey?: string },
): WorkshopTemplate | undefined {
  const recorded = definitionOf(row)?.template
  if (recorded) return recorded
  const typeKey = row.typeKey ?? ''
  return row.target.kind === 'gear' ? gearTemplate(schema, typeKey) : catalogTemplate(schema, typeKey)
}

/** The catalog's template for equipment: that of its type, else of the closest type above it. */
export function gearTemplate(schema: EffectiveGearSchema, typeKey: string) {
  for (const key of path(schema.gearTypes, typeKey)) {
    const template = schema.templates?.find(item => item.gearType === key)
    if (template) return template
  }
  return undefined
}

export function availableSlots(
  schema: EffectiveGearSchema,
  rows: readonly WorkshopRow[],
  holder: WorkshopRow | undefined,
  part: TypedPart,
  fitting: WorkshopSlot[],
) {
  if (!holder) return []
  const omitted =
    bikeFamilyOf(schema, part) || isType(schema, part, 'bike.power_meter')
      ? omittedSlots(holder, lookup(rows, holderOf(holder.at)))
      : undefined
  return fitting.filter(slot => !excluded(holder, slot) && !omitted?.includes(slot.key))
}

/** Positions a part fits that the configuration allows, by the recorded layout or else the catalog's. */
export function openSlots(
  schema: EffectiveGearSchema,
  parent: WorkshopRow,
  part: TypedPart,
  rows: readonly WorkshopRow[] = [],
) {
  const slots = bikeFamilyOf(schema, part)
    ? slotsFor(schema, parent, part)
    : fittingSlots(schema, layoutOf(schema, parent), part)
  return availableSlots(schema, rows, parent, part, slots)
}

/** Whether one part type is the other or a subtype of it, e.g. a front tire and a tire. */
function typesFit(schema: EffectiveGearSchema, a: string, b: string) {
  return path(schema.componentTypes, a).includes(b) || path(schema.componentTypes, b).includes(a)
}

/** Whether use or maintenance of a part is already recorded. */
function hasHistory({ lifetime, care }: WorkshopRow) {
  return (
    Object.values(lifetime).some(counter => counter.value > 0) || !!care?.definitions?.length || !!care?.series?.length
  )
}

/**
 * Whether a part takes over the recurring intervals of the one it replaces, unless the user decides otherwise. They
 * belong to the position, so a compatible part without a record of its own continues them. A part from stock that
 * was used or maintained before has its own state; there they are only offered.
 */
export function takesOverIntervals(
  schema: EffectiveGearSchema,
  source: WorkshopRow | undefined,
  typeKey: string,
  existing?: WorkshopRow,
) {
  return !!source && !!typeKey && typesFit(schema, source.typeKey, typeKey) && !(existing && hasHistory(existing))
}

/**
 * Whether a part can hold other parts: its template has positions, or it
 * already holds parts without a template.
 */
function isAssembly(schema: EffectiveGearSchema, row: WorkshopRow, holding: ReadonlySet<string | undefined>) {
  return !!assemblyTemplate(schema, row)?.slots?.length || holding.has(row.target.id)
}

/** The part's frozen template; the catalog's while its definition is not loaded. */
export function assemblyTemplate(schema: EffectiveGearSchema, row: WorkshopRow) {
  return row.identity ? row.identity.definition.template : catalogTemplate(schema, row.typeKey)
}

/** The catalog's template for a part type, e.g. the wheel's positions, also if it is no longer offered. */
function catalogTemplate(schema: EffectiveGearSchema, typeKey: string) {
  const key = defaultTemplate(templatesFor(schema, typeKey), typeKey)
  return schema.templates?.find(template => template.key === key)
}

/**
 * Positions the catalog knows for this kind of part on a parent whose recorded
 * definition has no template, e.g. equipment taken over without one. They
 * only suggest names for the free position. A part that belongs on an assembly,
 * e.g. a brake rotor on a wheel, gets the positions the assemblies have there.
 */
export function catalogSlots(schema: EffectiveGearSchema, parent: WorkshopRow | undefined, part: TypedPart) {
  if (
    !parent ||
    !part.typeKey ||
    definitionOf(parent)?.template ||
    bikeFamilyOf(schema, part) ||
    freeCrankMeter(schema, parent, part)
  )
    return []
  const direct = openSlots(schema, parent, part)
  return direct.length ? direct : assemblySlots(schema, layoutOf(schema, parent), part)
}

/** Positions of the assemblies in a layout that a part fits, under the names they have on the equipment. */
function assemblySlots(schema: EffectiveGearSchema, layout: WorkshopTemplate | undefined, part: TypedPart) {
  return (layout?.slots ?? []).flatMap(holder => {
    const inner = schema.templates?.find(template => template.key === holder.template)
    return fittingSlots(schema, inner, part).flatMap((slot): WorkshopSlot[] => {
      const key = holder.projects?.[slot.key]
      return key && !holder.omits?.includes(slot.key) ? [{ key, componentType: slot.componentType }] : []
    })
  })
}

/** Tells which equipment and assemblies among the rows can take a part. The rows are read once for all questions. */
export function partHolders(
  schema: EffectiveGearSchema,
  equipment: readonly WorkshopRow[],
  inventory: readonly WorkshopRow[],
) {
  const byId = new Map([...equipment, ...inventory].map(row => [row.target.id, row]))
  const holding = new Set(inventory.map(item => item.at.parentId))
  /** Whether a place is the part itself or somewhere on it. */
  const within = (place: WorkshopRow, part: WorkshopRow) => {
    const seen = new Set<string>()
    for (let id: string | undefined = place.target.id; id && !seen.has(id); id = byId.get(id)?.at.parentId) {
      if (id === part.target.id) return true
      seen.add(id)
    }
    return false
  }
  /** A bike position must actually be offered, even on an otherwise empty carrier. */
  function bikePlace(row: WorkshopRow, part: TypedPart, holder?: WorkshopRow) {
    const outer = holder ? [holder] : []
    if (bikeFamilyOf(schema, part)) return openSlots(schema, row, part, outer).length > 0
    const meterSlots = crankMeterSlots(schema, row, part)
    if (meterSlots) return !meterSlots.length || availableSlots(schema, outer, row, part, meterSlots).length > 0
  }
  function offersPlace(row: WorkshopRow, part: TypedPart, source?: WorkshopRow) {
    const holder = byId.get(row.at.parentId ?? row.at.gearId ?? '')
    const allowed = bikePlace(row, part, holder)
    if (allowed !== undefined) return allowed
    if (row.target.kind !== 'part') return true
    const omits = omittedSlots(row, holder)
    if (!isAssembly(schema, row, holding)) return false
    // An assembly taken over without a template still holds only what its kind of part has positions for.
    const all = (assemblyTemplate(schema, row) ?? catalogTemplate(schema, row.typeKey))?.slots ?? []
    // Where the assembly is mounted can rule out a position, e.g. the cassette of a front wheel.
    const slots = source?.at.parentId === row.target.id ? all : all.filter(slot => !omits?.includes(slot.key))
    return !part.typeKey || !all.length || slots.some(slot => isType(schema, part, slot.componentType))
  }
  return (row: WorkshopRow, part: TypedPart, source?: WorkshopRow, defs = defaultsFor(schema, source ?? part)) => {
    if (!usable(row) || !offersPlace(row, part, source)) return false
    if (row.target.kind === 'part') {
      if (source && within(row, source)) return false
      const p = defaultsFor(schema, row)
      if (
        p.behavior === 'fill' ||
        (p.scopes?.length && defs.scopes?.length && !defs.scopes.some(s => p.scopes?.includes(s)))
      )
        return false
    } else {
      const kind = schema.gearTypes.find(t => t.key === row.typeKey)
      const scope = row.scope ?? kind?.scope
      const role = row.identity?.definition.role ?? kind?.defaultAssignmentRoleKey
      if (!holdsParts(role) || (scope && defs.scopes?.length && !defs.scopes.includes(scope))) return false
      if (
        source?.identity?.presetGearTypeKey &&
        !path(schema.gearTypes, row.typeKey).includes(source.identity.presetGearTypeKey)
      )
        return false
    }
    if (defs.behavior === 'fill')
      return row.target.kind === 'part' && slotsFor(schema, row, part).some(s => s.requiresClosed?.length)
    return true
  }
}

/** The equipment and assemblies that can take a part. */
export function targets(
  schema: EffectiveGearSchema,
  equipment: readonly WorkshopRow[],
  inventory: readonly WorkshopRow[],
  part: TypedPart,
  source?: WorkshopRow,
) {
  const accepts = partHolders(schema, equipment, inventory)
  const defs = defaultsFor(schema, source ?? part)
  return [...equipment, ...inventory].filter(row => accepts(row, part, source, defs))
}

export function replacementSlot(
  schema: EffectiveGearSchema,
  parent: WorkshopRow | undefined,
  source: WorkshopRow | undefined,
  part: TypedPart,
) {
  const slots = slotsFor(schema, parent, part)
  const current = parent && definitionOf(parent)?.template?.slots?.find(s => s.key === source?.at.slot)
  const next =
    slots.find(s => s.key === source?.at.slot) ??
    slots.find(s => s.alternative && s.alternative === current?.alternative)
  return { current, next }
}

export function acceptsReplacement(
  schema: EffectiveGearSchema,
  parent: WorkshopRow | undefined,
  source: WorkshopRow | undefined,
  candidate: WorkshopRow,
) {
  if (
    !parent ||
    !source ||
    source.target.id === candidate.target.id ||
    (parent.target.kind === 'part' && parent.target.id === candidate.target.id)
  )
    return false
  if (!usable(candidate) || (!candidate.at.free && !parentKey(candidate))) return false
  const defs = defaultsFor(schema, candidate)
  if (defs.behavior === 'fill') return false
  const family = bikeFamilyOf(schema, candidate)
  if (family !== bikeFamilyOf(schema, source) || (family && !openSlots(schema, parent, candidate).length)) return false
  const { current, next } = replacementSlot(schema, parent, source, candidate)
  if (!family && current && !next) return false
  // Without a typed position the replacement must be a part of the same kind.
  if (!family && !next && !typesFit(schema, source.typeKey, candidate.typeKey)) return false
  const expected = next?.speedAttribute && parent.identity?.definition.numbers?.[next.speedAttribute]
  const actual = defs.speedAttribute && candidate.identity?.definition.numbers?.[defs.speedAttribute]
  if (expected && actual && expected !== actual) return false
  if (parent.scope && defs.scopes?.length && !defs.scopes.includes(parent.scope)) return false
  if (
    parent.target.kind === 'gear' &&
    candidate.identity?.presetGearTypeKey &&
    !path(schema.gearTypes, parent.typeKey).includes(candidate.identity.presetGearTypeKey)
  )
    return false
  return true
}
