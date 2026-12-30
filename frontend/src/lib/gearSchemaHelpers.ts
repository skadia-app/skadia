// Schema-driven lookup helpers operating on the generated GearSchema type.
// All functions accept a GearSchema instance (pass generated directly or via getActiveSchema()).

import type { GearSchema, GearType, Attribute, OptionValue } from './generatedGearSchema'
import type { GearDefaultSportPredicate } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { localizeString } from '@/i18n/localizedString'
import { SUPPORTED_LANGUAGES, type SupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import type { GearCategoryScope, GearTypeOption } from './gearSchemaTypes'
import { isGearCategoryScope } from './gearSchemaTypes'

type GearSchemaLabelSource = {
  key?: string
  labelDe: string
  labels?: Parameters<typeof localizeString>[0]
}

export function gearSchemaLabel(item: GearSchemaLabelSource, language?: SupportedLanguage): string {
  return (
    localizeString(item.labels, language) ||
    item.labelDe ||
    Object.values(item.labels ?? {}).find(Boolean) ||
    item.key ||
    ''
  )
}

export function gearSchemaLabelCandidates(item: GearSchemaLabelSource): string[] {
  const labels = new Set<string>()
  if (item.labelDe) labels.add(item.labelDe)
  for (const language of SUPPORTED_LANGUAGES) {
    const label = localizeString(item.labels, language)
    if (label) labels.add(label)
  }
  return [...labels]
}

/** Localized label of a part type, or undefined for an unknown key, e.g. a type entered as text. */
export function componentTypeLabel(
  schema: Pick<GearSchema, 'componentTypes'>,
  typeKey: string,
  language?: SupportedLanguage,
): string | undefined {
  const type = componentTypeMap(schema).get(typeKey)
  return type && gearSchemaLabel(type, language)
}

/** Localized label of an activity gear assignment role, or undefined for an unknown key. */
export function assignmentRoleLabel(
  schema: GearSchema,
  roleKey: string,
  language?: SupportedLanguage,
): string | undefined {
  const role = schema.assignmentRoles.find(item => item.key === roleKey)
  return role ? gearSchemaLabel(role, language) : undefined
}

/** Whether gear of this type is assigned to activities as their primary gear by default. */
export function gearTypeDefaultsToPrimary(schema: GearSchema, typeKey: string): boolean {
  return schema.gearTypes.find(item => item.key === typeKey)?.defaultAssignmentRoleKey === 'primary'
}

// ── Path label helpers ────────────────────────────────────────────────────────

function gearTypeAncestors(schema: GearSchema, typeKey: string): GearType[] {
  return typeAncestry(typesByKey(schema.gearTypes), typeKey).reverse()
}

/** The names along a type path; a type named like the one above it is not repeated. */
export function typePathNames(path: readonly Parameters<typeof gearSchemaLabel>[0][], language?: SupportedLanguage) {
  return path.map(item => gearSchemaLabel(item, language)).filter((name, index, names) => name !== names[index - 1])
}

export function gearTypePathLabel(schema: GearSchema, typeKey: string, language?: SupportedLanguage): string {
  const path = gearTypeAncestors(schema, typeKey)
  if (path.length === 0) return typeKey
  return typePathNames(path, language).join(' / ')
}

const LEGACY_GEAR_TYPE_LABELS: Record<string, string> = {
  bike: 'Fahrrad',
  e_bike: 'E-Bike',
  shoes: 'Schuhe',
  goggles: 'Brille/Goggle',
  ski: 'Ski',
  paddle: 'Paddel',
  climbing_harness: 'Klettergurt',
  other: 'Sonstiges',
}

const LEGACY_GEAR_TYPE_SCOPES: Partial<Record<string, GearCategoryScope>> = {
  e_bike: 'bike',
  climbing_harness: 'climb',
}

/** The name of an equipment type; equipment stored with a part type gets the name of that part. Undefined if unknown. */
export function knownGearTypeLabel(
  schema: GearSchema,
  typeKey: string,
  language?: SupportedLanguage,
): string | undefined {
  const path = gearTypePathLabel(schema, typeKey, language)
  if (path !== typeKey) return path
  return LEGACY_GEAR_TYPE_LABELS[typeKey] ?? componentTypeLabel(schema, typeKey, language)
}

/** The name of an equipment type for display, which never shows the key of an unknown type. */
export function gearTypeLabel(schema: GearSchema, typeKey: string, language?: SupportedLanguage): string {
  return (
    knownGearTypeLabel(schema, typeKey, language) ?? i18n.t('workshop.review.classification.unknown', { lng: language })
  )
}

export function gearTypeScope(schema: GearSchema, typeKey: string, fallbackScope?: string | null): GearCategoryScope {
  if (isGearCategoryScope(fallbackScope)) return fallbackScope
  const legacyScope = LEGACY_GEAR_TYPE_SCOPES[typeKey]
  if (legacyScope) return legacyScope
  const scope = schema.gearTypes.find(t => t.key === typeKey)?.scope
  return isGearCategoryScope(scope) ? scope : 'other'
}

export function gearTypeAppliesToTarget(schema: GearSchema, sourceTypeKey: string, targetTypeKey: string): boolean {
  return (
    sourceTypeKey === targetTypeKey ||
    typeAncestry(typesByKey(schema.gearTypes), targetTypeKey).some(type => type.parentKey === sourceTypeKey)
  )
}

export function gearMatchesCategoryScope(
  gear: { type: string; scope?: string | null },
  scope: GearCategoryScope,
  schema: GearSchema,
): boolean {
  return gearTypeScope(schema, gear.type, gear.scope) === scope
}

// ── Scope-aware type options ──────────────────────────────────────────────────

// Checks whether a gear type (by its scope field) belongs to a category scope.
// The generated GearType has a 'scope' field set by the YAML generator.
export function gearTypeMatchesScope(typeKey: string, scope: GearCategoryScope, schema: GearSchema): boolean {
  return gearTypeScope(schema, typeKey) === scope
}

/** Whether a key belongs to an entry the account added itself rather than to the shared catalog. */
export function isPersonalKey(key: string) {
  return key.startsWith('personal.')
}

/** Whether a type is one the account has deleted; it stays hidden in the catalog to name the items recorded with it. */
export function isRemovedType(type: { key: string; hidden?: boolean }) {
  return !!type.hidden && isPersonalKey(type.key)
}

/** The type of a new item like one of this type: a deleted type gives way to the closest one above it, if any. */
export function typeForNew(
  types: readonly { key: string; parentKey?: string; hidden?: boolean }[] | undefined,
  key: string,
) {
  const ancestry = typeAncestry(typesByKey(types), key)
  return ancestry.length ? (ancestry.find(type => !isRemovedType(type))?.key ?? '') : key
}

function hasManualChild(schema: GearSchema, typeKey: string): boolean {
  // A parent type that has at least one selectable child should not appear itself
  // as a selectable option (user selects the leaf, not the parent).
  // The generated schema does not have a manual_selectable flag; we use the
  // heuristic that if any gear type has parentKey === typeKey it is a parent.
  // Adding a personal subtype must not remove an existing type from the picker.
  return schema.gearTypes.some(gt => gt.parentKey === typeKey && !isPersonalKey(gt.key))
}

export function gearTypeOptionsForScope(
  schema: GearSchema,
  scope: GearCategoryScope,
  language?: SupportedLanguage,
): GearTypeOption[] {
  return offered(schema.gearTypes)
    .filter(gt => gearTypeMatchesScope(gt.key, scope, schema))
    .filter(gt => gt.defaultAssignmentRoleKey !== 'consumable')
    .filter(gt => !hasManualChild(schema, gt.key))
    .map(gt => ({ value: gt.key, label: gearTypePathLabel(schema, gt.key, language) }))
    .sort((a, b) => a.label.localeCompare(b.label, language ?? FALLBACK_LANGUAGE))
}

/**
 * The equipment type with exactly this name, also one the list only offers through its subtypes, e.g. "Running shoes".
 * An offered type wins over a wider one of the same name; a name several types share stays open.
 */
export function gearTypeNamed(
  schema: GearSchema,
  text: string,
  scope?: GearCategoryScope,
  language?: SupportedLanguage,
): string | undefined {
  const name = text.trim().toLowerCase()
  if (!name) return undefined
  const matches = offered(schema.gearTypes).filter(
    type =>
      type.defaultAssignmentRoleKey !== 'consumable' &&
      (!scope || gearTypeMatchesScope(type.key, scope, schema)) &&
      [gearSchemaLabel(type, language), gearTypePathLabel(schema, type.key, language)].some(
        label => label.toLowerCase() === name,
      ),
  )
  const listed = matches.filter(type => !hasManualChild(schema, type.key))
  const [match, other] = listed.length ? listed : matches
  return other ? undefined : match?.key
}

// ── Attribute helpers ─────────────────────────────────────────────────────────

/** Stored values, whose hidden fields are kept, or 'all' for every field a value is valid for. */
type HiddenFields = Readonly<Record<string, unknown>> | null | 'all'

/** Fields to offer for an equipment type. Fields the catalog hides appear only with a stored value. */
export function gearTypeAttributes(schema: GearSchema, typeKey: string, hidden?: HiddenFields): Attribute[] {
  return resolveAttributes(schema, gearTypeAncestors(schema, typeKey), hidden)
}

/** Fields to offer for a part type. Fields the catalog hides appear only with a stored value. */
export function componentTypeAttributes(schema: GearSchema, typeKey: string, hidden?: HiddenFields): Attribute[] {
  return resolveAttributes(schema, typeAncestry(componentTypeMap(schema), typeKey).reverse(), hidden)
}

function resolveAttributes(
  schema: GearSchema,
  types: readonly { attributeKeys?: string[]; hiddenAttributeKeys?: string[] }[],
  hidden?: HiddenFields,
): Attribute[] {
  const attrByKey = new Map(schema.attributes.map(a => [a.key, a]))
  const offered = new Map<string, boolean>()
  for (const type of types) {
    for (const key of type.attributeKeys ?? []) offered.set(key, true)
    for (const key of type.hiddenAttributeKeys ?? []) offered.set(key, false)
  }
  return [...offered].flatMap(([key, shown]) => {
    const attr = attrByKey.get(key)
    return attr && (shown || hidden === 'all' || hidden?.[key] != null) ? [withEffectiveUnits(schema, attr)] : []
  })
}

/** Types or templates to offer: without hidden ones, except the one already chosen. */
export function offered<T extends { key: string; hidden?: boolean }>(
  items: readonly T[] | undefined,
  chosen?: string,
): T[] {
  return (items ?? []).filter(item => !item.hidden || item.key === chosen)
}

/** Whether a stored technical number has a finite value and a unit offered by this field. */
export function validUnitNumber(field: Pick<Attribute, 'allowedUnits'>, value: unknown): boolean {
  return (
    value != null &&
    typeof value === 'object' &&
    'value' in value &&
    Number.isFinite(value.value) &&
    'unit' in value &&
    typeof value.unit === 'string' &&
    !!field.allowedUnits?.includes(value.unit)
  )
}

function withEffectiveUnits(schema: GearSchema, attr: Attribute): Attribute {
  const allowedUnits = attr.allowedUnits?.length
    ? attr.allowedUnits
    : schema.unitGroups?.find(group => group.key === attr.unitGroup)?.allowedUnits
  const subfields = attr.subfields?.map(field => withEffectiveUnits(schema, field))
  return allowedUnits === attr.allowedUnits && !subfields ? attr : { ...attr, allowedUnits, subfields }
}

const typeMaps = new WeakMap<readonly unknown[], ReadonlyMap<string, unknown>>()

/** Types by their key, built once per list. */
export function typesByKey<T extends { key: string }>(types: readonly T[] = []): ReadonlyMap<string, T> {
  let map = typeMaps.get(types) as ReadonlyMap<string, T> | undefined
  if (!map) {
    map = new Map(types.map(type => [type.key, type]))
    typeMaps.set(types, map)
  }
  return map
}

/** Remembers what is derived from a schema for a key, as long as the schema exists. */
export function perSchema<S extends object, K, T, R extends unknown[]>(derive: (schema: S, key: K, ...rest: R) => T) {
  const results = new WeakMap<S, Map<K, T>>()
  return (schema: S, key: K, ...rest: R): T => {
    const known = results.get(schema) ?? new Map<K, T>()
    results.set(schema, known)
    if (!known.has(key)) known.set(key, derive(schema, key, ...rest))
    return known.get(key) as T
  }
}

export function componentTypeMap(schema: Pick<GearSchema, 'componentTypes'>) {
  return typesByKey(schema.componentTypes)
}

/** The type followed by the types above it; ends at an unknown type or a circle. */
export function typeAncestry<T extends { parentKey?: string }>(types: ReadonlyMap<string, T>, key: string): T[] {
  const result: T[] = []
  for (let type = types.get(key); type && !result.includes(type); type = types.get(type.parentKey ?? ''))
    result.push(type)
  return result
}

/** Whether equipment with this assignment role takes parts; supplies and sensors do not. */
export function holdsParts(assignmentRole: string | undefined): boolean {
  return assignmentRole !== 'consumable' && assignmentRole !== 'sensor'
}

export function schemaAttributeDefaults(
  types: readonly { key: string; parentKey?: string }[],
  typeKey: string,
  defaults: Readonly<Record<string, Record<string, unknown>>> | undefined,
): Record<string, unknown> {
  if (!defaults) return {}
  const ancestors = typeAncestry(typesByKey(types), typeKey).reverse()
  return Object.assign({}, ...ancestors.map(type => defaults[type.key]))
}

// ── Option set resolution (supports future extends chain) ─────────────────────

export function optionSetOptions(schema: GearSchema, optionSetKey: string | undefined): OptionValue[] {
  if (!optionSetKey) return []
  const os = schema.optionSets.find(o => o.key === optionSetKey)
  return os?.options ?? []
}

// ── Subcategory → default sport predicates ───────────────────────────────────
//
// Maps a (typeKey, subcategoryValue) pair to a list of GearDefaultSportPredicate
// entries that make sense as defaults for that subcategory.  Callers use this to
// pre-populate the sports tab when applicable_sport_predicates is empty and the
// item already carries a subcategory attribute.
//
// Returns [] for unknown combinations so callers can fall back to a type-level
// default or leave the list empty.

type SubcategoryMap = Record<string, GearDefaultSportPredicate[]>

function predicates(...sportTypes: string[]): GearDefaultSportPredicate[] {
  return sportTypes.map(sport_type => ({ sport_type }))
}

// Indexed by typeKey prefix.  All apparel.* variants share one key ('apparel.*').
// Note: 'skiing' (sport_type) has lifecycle=broad_fallback and selectable=false in the taxonomy.
// The selectable canonical type for resort skiing is 'alpine_skiing'.
// 'backcountry_skiing' and 'cross_country_skiing' are intentionally omitted here to keep
// defaults simple; users can add them manually.
const HELMET_MAP: SubcategoryMap = {
  road_bike: predicates('cycling'),
  mtb: predicates('cycling'),
  full_face_dh: predicates('cycling'),
  ski: predicates('alpine_skiing', 'snowboarding'),
  climb: predicates('rock_climbing'),
  equestrian: predicates('horseback_riding'),
}

const GOGGLES_MAP: SubcategoryMap = {
  ski: predicates('alpine_skiing', 'snowboarding'),
  swim: predicates('swimming'),
  dh: predicates('cycling'),
  mx: predicates('motorcycling'),
  // 'sun' intentionally omitted — general-purpose, no specific sport
}

const APPAREL_MAP: SubcategoryMap = {
  cycling: predicates('cycling'),
  running: predicates('running'),
  hiking: predicates('hiking'),
  // mirrors HELMET_MAP/GOGGLES_MAP: ski apparel covers alpine_skiing and snowboarding
  ski: predicates('alpine_skiing', 'snowboarding'),
  climbing: predicates('rock_climbing'),
  swimming: predicates('swimming'),
  // 'general' intentionally omitted — no specific sport
}

export function defaultSportsForSubcategory(
  typeKey: string,
  subcategoryValue: string | undefined,
): GearDefaultSportPredicate[] {
  if (!subcategoryValue) return []

  if (typeKey === 'helmet') {
    return HELMET_MAP[subcategoryValue] ?? []
  }
  if (typeKey === 'goggles') {
    return GOGGLES_MAP[subcategoryValue] ?? []
  }
  // All apparel.* leaf types share the same subcategory option set.
  if (typeKey.startsWith('apparel.')) {
    return APPAREL_MAP[subcategoryValue] ?? []
  }

  return []
}
