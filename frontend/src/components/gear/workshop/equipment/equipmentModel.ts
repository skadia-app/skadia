import type { Gear, GearDefaultSportPredicate, GearStatus } from '@/api/types'
import type { WorkshopIdentityInput, WorkshopLink, WorkshopRef, WorkshopRow } from '@/api/workshop'
import { withoutEmptyValues } from '@/lib/emptyValue'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearTypeAppliesToTarget, gearTypeAttributes } from '@/lib/gearSchemaHelpers'
import { isGearCategoryScope } from '@/lib/gearSchemaTypes'
import { type CounterMetric, isWholeMetric } from '@/lib/gearUsageMetrics'
import { isPastInstant } from '../changeTimeValue'
import { withRecorded, withSerial } from '../editor/catalog'
import { identityCodeKeys, identityCodeProblem } from '../identityCodes'
import { cleanLinks, linksProblem } from '../identityLinks'
import { isWorkshopDay } from '../dates'
import { confirmed } from '../rows'
import { EquipmentError, type EquipmentChange, type EquipmentOpeningValue, type EquipmentTime } from './equipmentTypes'

interface EquipmentEvidence {
  gear?: Gear
  row?: WorkshopRow
}

function existingId({ gear, row }: EquipmentEvidence) {
  if (row && (row.target.kind !== 'gear' || (gear && row.target.id !== gear.id)))
    throw new EquipmentError('missingEquipment')
  const id = row?.target.id ?? gear?.id
  if (!id) throw new EquipmentError('missingEquipment')
  return id
}

const padDate = (value: string | null | undefined) => value?.split('T')[0]

export function effectiveEquipment({ gear, row }: EquipmentEvidence): Gear | undefined {
  if (!row) return gear
  if (row.target.kind !== 'gear') return undefined
  const identity = row.identity
  // A journal snapshot is complete. Missing optional fields in it may have
  // been cleared, so live compatibility columns cannot fill those blanks.
  const predicate = identity ? identity.applicableSportPredicates : gear?.applicable_sport_predicates
  const status = row.at.state
  return {
    id: row.target.id,
    user_id: gear?.user_id ?? '',
    name: identity?.name ?? row.name,
    type: identity?.typeKey ?? row.typeKey,
    scope: identity?.scope ?? row.scope ?? gear?.scope,
    sub_type: identity ? (identity.subType ?? null) : gear?.sub_type,
    brand: identity ? (identity.brand ?? null) : (row.brand ?? gear?.brand),
    model: identity ? (identity.model ?? null) : (row.model ?? gear?.model),
    purchased_at: identity ? (identity.purchasedAt ?? null) : gear?.purchased_at,
    weight_g: identity ? (identity.weightG ?? null) : gear?.weight_g,
    notes: identity ? (identity.notes ?? null) : gear?.notes,
    // The equipment form edits the serial number as one of the attributes.
    attributes: identity
      ? { ...identity.attributes, ...(identity.serialNumber ? { serial_number: identity.serialNumber } : {}) }
      : (row.attributes ?? gear?.attributes),
    modifiers: identity ? (identity.modifiers ?? {}) : gear?.modifiers,
    applicable_sport_predicates: predicate ?? [],
    default_sport_predicates: identity ? (predicate ?? null) : gear?.default_sport_predicates,
    status: status === 'active' || status === 'stored' || status === 'retired' ? status : (gear?.status ?? 'active'),
    is_retired: status === 'retired' || (status === 'unknown' && !!gear?.is_retired),
    retired_at: gear?.retired_at,
    total_distance_m: row.lifetime.distance_m?.value ?? gear?.total_distance_m ?? 0,
    total_elevation_gain_m: row.lifetime.elevation_gain_m?.value ?? gear?.total_elevation_gain_m ?? 0,
    total_elevation_loss_m: row.lifetime.elevation_loss_m?.value ?? gear?.total_elevation_loss_m ?? 0,
    total_time_s: row.lifetime.elapsed_time_s?.value ?? gear?.total_time_s ?? 0,
    total_moving_time_s: row.lifetime.moving_time_s?.value ?? gear?.total_moving_time_s ?? 0,
    total_activities: row.lifetime.activity_count?.value ?? gear?.total_activities ?? 0,
    created_at: gear?.created_at ?? '',
    review_status: row.review,
    source_document_id: gear?.source_document_id,
  }
}

export function supportsEquipmentIdentity(evidence: EquipmentEvidence) {
  return (
    !evidence.row || (evidence.row.target.kind === 'gear' && !evidence.row.classification && confirmed(evidence.row))
  )
}

/** Changed equipment fields; links have no place in the legacy gear record and travel beside it. */
export type EquipmentPatch = Partial<Gear> & { links?: WorkshopLink[] }

function equipmentIdentity(
  evidence: EquipmentEvidence,
  patch: EquipmentPatch,
  schema: EffectiveGearSchema,
): WorkshopIdentityInput {
  if (!supportsEquipmentIdentity(evidence)) throw new EquipmentError('classification')
  const source = effectiveEquipment(evidence)
  const previous = evidence.row?.identity
  const type = patch.type ?? source?.type ?? ''
  const gearType = schema.gearTypes.find(candidate => candidate.key === type)
  if (!gearType || schema.componentTypes?.some(component => component.key === type))
    throw new EquipmentError('unknownType', type)
  const name = (patch.name ?? source?.name ?? '').trim()
  const purchasedAt = padDate(patch.purchased_at === undefined ? source?.purchased_at : patch.purchased_at)
  const weightG = patch.weight_g === undefined ? source?.weight_g : patch.weight_g
  if (
    !name ||
    (purchasedAt && !isWorkshopDay(purchasedAt)) ||
    (weightG != null && (!Number.isInteger(weightG) || weightG < 0 || weightG > 2_147_483_647))
  ) {
    throw new EquipmentError('invalidMetadata')
  }
  const attrs = patch.attributes === undefined ? source?.attributes : patch.attributes
  if (patch.attributes !== undefined && identityCodeKeys.some(key => identityCodeProblem(key, attrs?.[key])))
    throw new EquipmentError('invalidCodes')
  const links = patch.links && cleanLinks(patch.links)
  if (links && linksProblem(links)) throw new EquipmentError('invalidLinks')
  const priorTemplate =
    previous?.templateKey ?? evidence.row?.definition?.template?.key ?? previous?.definition?.template?.key
  const template = priorTemplate
    ? withRecorded(schema, evidence.row, { typeKey: type, templateKey: priorTemplate }).templates?.find(
        item => item.key === priorTemplate,
      )
    : undefined
  const templateKey =
    template?.gearType && gearTypeAppliesToTarget(schema, template.gearType, type) ? template.key : undefined
  if (priorTemplate && !templateKey && source?.type === type) throw new EquipmentError('templateUnavailable')
  const requestedScope = patch.scope ?? (source?.type === type ? source.scope : undefined)
  // Free-form types retain the category selected in the equipment form.
  const scope = type === 'other' && isGearCategoryScope(requestedScope) ? requestedScope : gearType.scope
  return withSerial({
    name,
    typeKey: type,
    scope,
    condition: previous?.condition ?? (source ? 'used' : 'new'),
    templateKey,
    subType: (patch.sub_type === undefined ? source?.sub_type : patch.sub_type) ?? undefined,
    brand: (patch.brand === undefined ? source?.brand : patch.brand) ?? undefined,
    model: (patch.model === undefined ? source?.model : patch.model) ?? undefined,
    purchasedAt,
    notes: (patch.notes === undefined ? source?.notes : patch.notes) ?? undefined,
    weightG: weightG ?? undefined,
    attributes: attrs ? withoutEmptyValues(attrs) : undefined,
    modifiers: (patch.modifiers === undefined ? source?.modifiers : patch.modifiers) ?? undefined,
    applicableSportPredicates:
      patch.applicable_sport_predicates ?? patch.default_sport_predicates ?? source?.applicable_sport_predicates,
    // The form lists the serial number only where the type has the field; another type must not lose it.
    serialNumber: source?.type !== type && !attrs?.serial_number ? previous?.serialNumber : undefined,
    freeFields: previous?.freeFields,
    preferredUnits: previous?.preferredUnits,
    // A journal snapshot is complete: edits that do not touch the links keep them.
    links: links ?? previous?.links,
  } satisfies WorkshopIdentityInput)
}

function equipmentTime(time: EquipmentTime) {
  if (
    !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$/.test(time.at) ||
    !isWorkshopDay(time.at.slice(0, 10)) ||
    !isPastInstant(time.at)
  ) {
    throw new EquipmentError('invalidTime')
  }
  return time
}

function change(
  kind: string,
  target: WorkshopRef,
  time: EquipmentTime,
  data: object,
  supersedes?: string,
): EquipmentChange {
  equipmentTime(time)
  return {
    kind,
    target,
    at: time.at,
    beforeId: time.beforeId,
    supersedes,
    data: time.anchor ? { ...data, anchor: time.anchor } : data,
  }
}

export function equipmentEditChanges(
  evidence: EquipmentEvidence,
  patch: EquipmentPatch,
  time: EquipmentTime,
  schema: EffectiveGearSchema,
): EquipmentChange[] {
  return [
    change('edit', { kind: 'gear', id: existingId(evidence) }, time, {
      identity: equipmentIdentity(evidence, patch, schema),
    }),
  ]
}

export function equipmentSportsChanges(
  evidence: EquipmentEvidence,
  predicates: GearDefaultSportPredicate[],
  time: EquipmentTime,
  schema: EffectiveGearSchema,
) {
  return equipmentEditChanges(evidence, { applicable_sport_predicates: predicates }, time, schema)
}

export function geometryBindings(type: string, schema: EffectiveGearSchema) {
  return gearTypeAttributes(schema, type)
    .filter(attr => (attr.valueType === 'geometry' || attr.valueType === 'object') && attr.subfields?.length)
    .map(attr => [attr.key, attr.key.replace(/^[^.]+\./, '')] as const)
}

export function equipmentGeometryItem(gear: Gear, schema: EffectiveGearSchema) {
  const attributes = { ...gear.attributes }
  for (const [full, short] of geometryBindings(gear.type, schema)) {
    if (!Object.hasOwn(attributes, short) && Object.hasOwn(attributes, full)) attributes[short] = attributes[full]
  }
  return { ...gear, attributes }
}

export function equipmentGeometryChanges(
  evidence: EquipmentEvidence,
  patch: Record<string, unknown>,
  time: EquipmentTime,
  schema: EffectiveGearSchema,
) {
  const source = effectiveEquipment(evidence)
  if (!source) throw new EquipmentError('missingEquipment')
  const attributes = { ...source.attributes }
  for (const [full, short] of geometryBindings(source.type, schema)) {
    if (!Object.hasOwn(patch, short)) continue
    const key = !Object.hasOwn(attributes, short) && Object.hasOwn(attributes, full) ? full : short
    attributes[key] = patch[short]
  }
  return equipmentEditChanges(evidence, { attributes }, time, schema)
}

/** Changes the status; the parts to store come off first, each assembly with all that sits in it. */
export function equipmentStatusChanges(
  evidence: EquipmentEvidence,
  status: GearStatus,
  time: EquipmentTime,
  store: readonly WorkshopRow[] = [],
): EquipmentChange[] {
  const moves = store.filter(row => !row.at.parentId).map(row => ({ partId: row.target.id }))
  return [
    ...(moves.length ? [change('move', { kind: 'part', id: moves[0].partId }, time, { moves })] : []),
    change('status', { kind: 'gear', id: existingId(evidence) }, time, { state: status }),
  ]
}

export function equipmentZoneChanges(zone: string, time: EquipmentTime): EquipmentChange[] {
  // The account zone is independent of activity timestamps.
  return [change('zone', { kind: 'account' }, { at: time.at }, { zone })]
}

function entryBalances(values: readonly EquipmentOpeningValue[]) {
  return Object.fromEntries(values.map(entry => [entry.metric, entry.value]))
}

/** Whether the usage up to a point in time is already recorded in the journal; it is corrected in the history. */
export function hasRecordedOpening(row: WorkshopRow | undefined, metric: CounterMetric) {
  return row?.lifetime[metric]?.opening?.source === 'manual'
}

export function equipmentOpeningChanges(
  evidence: EquipmentEvidence,
  values: readonly EquipmentOpeningValue[],
  time: EquipmentTime,
): EquipmentChange[] {
  if (!values.length) return []
  return equipmentOpeningsFor({ kind: 'gear', id: existingId(evidence) }, values, time)
}

function equipmentOpeningsFor(target: WorkshopRef, values: readonly EquipmentOpeningValue[], time: EquipmentTime) {
  if (
    new Set(values.map(value => value.metric)).size !== values.length ||
    values.some(
      entry =>
        !Number.isFinite(entry.value) ||
        entry.value < 0 ||
        (isWholeMetric(entry.metric) && !Number.isSafeInteger(entry.value)),
    )
  ) {
    throw new EquipmentError('openingValues')
  }
  const changes: EquipmentChange[] = []
  for (const estimated of [false, true]) {
    const group = values.filter(entry => !!entry.estimated === estimated)
    if (group.length) changes.push(change('opening', target, time, { balances: entryBalances(group), estimated }))
  }
  return changes
}
