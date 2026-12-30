import type { ReactNode, Ref } from 'react'
import type { Gear, GearComponent, GearDefaultSportPredicate } from '@/api/types'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { GearCategoryScope } from '@/lib/gearSchemaTypes'
import type { SportModifierKey } from '@/lib/sportModifiers'
import { GearApplicableModifierKeys as GEAR_DEFAULT_MODIFIER_KEYS } from '@/lib/generatedGearApplicableModifiers'
import { gearTypeAttributes, gearTypeScope } from '@/lib/gearSchemaHelpers'
import { withoutEmptyValues } from '@/lib/emptyValue'
import { isIdentityCodeKey } from '../workshop/identityCodes'
import { predicateRowFromPredicate, type GearPredicateRow } from '../sportPredicateRows'

export type GearModifierValues = Partial<Record<SportModifierKey, boolean>>
const GEAR_MODIFIER_ATTRIBUTE_KEY = 'bike.modifier'
const LOCAL_ID_PREFIX = 'local-'
export const MULLET_WHEEL_PAIR = {
  front: 'bike.wheel_size_front',
  rear: 'bike.wheel_size_rear',
  unified: 'bike.wheel_size',
} as const

export interface GearFormProps {
  gear?: Gear | null
  /** The category new equipment starts in; it can be changed in the form. */
  categoryScope?: GearCategoryScope
  onSave: (data: Partial<Gear>) => void
  onCancel: () => void
  isSaving?: boolean
  /** Names the submit button when it leads to a review instead of saving. */
  submitLabel?: string
  /** Whether the parts list shows for the chosen type; it does by default. */
  showComponents?: (type: string) => boolean
  /** Fields right after type and name for the chosen type, owned by the caller. */
  renderStart?: (type: string) => ReactNode
  /** Further fields after the notes for the chosen type, owned by the caller. */
  renderExtras?: (type: string) => ReactNode
  /** The catalog for the chosen type; that of the account by default. */
  catalogFor?: (schema: EffectiveGearSchema, type: string) => EffectiveGearSchema
  /** Entries of another instance of this form to continue with. */
  draft?: GearFormDraft
  /** Holds the current entries, to continue with them in another instance. */
  draftRef?: Ref<GearFormDraft>
}

/** Everything entered in the form, saved or not. */
export interface GearFormDraft {
  name: string
  type: string
  customTypeLabel: string
  subType: string
  brand: string
  model: string
  purchasedAt: string
  defaultPredicateRows: GearPredicateRow[]
  attributeEdits: Record<string, unknown>
  modifiers: GearModifierValues
  notes: string
  /** Grams. */
  weightG?: number
  componentEdits: GearComponent[] | null
  chosenCategory: GearCategoryScope | ''
}

export function initialGearFormDraft(gear: Gear | null | undefined, categoryScope?: GearCategoryScope): GearFormDraft {
  return {
    name: gear?.name ?? '',
    type: gear?.type ?? '',
    customTypeLabel: '',
    subType: gear?.sub_type ?? '',
    brand: gear?.brand ?? '',
    model: gear?.model ?? '',
    purchasedAt: gear?.purchased_at?.split('T')[0] ?? '',
    defaultPredicateRows: (gear?.applicable_sport_predicates ?? []).map((predicate, index) =>
      predicateRowFromPredicate(predicate, `default-${index}`),
    ),
    attributeEdits: {},
    modifiers: modifierValuesFromGear(gear),
    notes: gear?.notes ?? '',
    weightG: gear?.weight_g ?? undefined,
    componentEdits: null,
    chosenCategory: gear ? '' : (categoryScope ?? ''),
  }
}

function modifierValuesFromGear(gear: Gear | null | undefined): GearModifierValues {
  const out: GearModifierValues = {}
  const rawModifiers = gear?.modifiers ?? {}
  for (const key of GEAR_DEFAULT_MODIFIER_KEYS) {
    const value = rawModifiers[key]
    if (value === true || value === 'true') out[key] = true
  }

  const legacyModifier = String(
    (gear?.attributes as Record<string, unknown> | null | undefined)?.[GEAR_MODIFIER_ATTRIBUTE_KEY] ?? '',
  )
  if (legacyModifier === 'ebike' || legacyModifier === 'ebike.speed') out.is_electric = true
  if (legacyModifier === 'virtual') out.is_virtual = true
  return out
}

export function editableAttributes(schema: EffectiveGearSchema, type: string, values: Record<string, unknown>) {
  if (!type) return []
  // Catalog-wide identity codes have their own inputs.
  return gearTypeAttributes(schema, type, values).filter(
    attr => attr.key !== GEAR_MODIFIER_ATTRIBUTE_KEY && !isIdentityCodeKey(attr.key),
  )
}

function attributesForSave(
  schema: EffectiveGearSchema,
  type: string,
  values: Record<string, unknown>,
  stored?: Gear['attributes'],
) {
  const allowed = new Set(editableAttributes(schema, type, values).map(attr => attr.key))
  const isMullet = values[MULLET_WHEEL_PAIR.unified] === 'mullet'
  return Object.fromEntries(
    Object.entries(withoutEmptyValues(values)).filter(([key]) => {
      if (key === GEAR_MODIFIER_ATTRIBUTE_KEY) return false
      if (!allowed.has(key) && !isIdentityCodeKey(key) && !Object.hasOwn(stored ?? {}, key)) return false
      return isMullet || (key !== MULLET_WHEEL_PAIR.front && key !== MULLET_WHEEL_PAIR.rear)
    }),
  )
}

export function newComponent(data: Partial<GearComponent>, gearId: string): GearComponent {
  return {
    ...data,
    id: `${LOCAL_ID_PREFIX}${Date.now()}`,
    gear_id: gearId,
    name: data.name ?? data.type ?? '',
    type: data.type ?? '',
    slot_key: data.slot_key ?? null,
    total_distance_m: data.total_distance_m ?? 0,
    total_elevation_gain_m: data.total_elevation_gain_m ?? 0,
    total_elevation_loss_m: data.total_elevation_loss_m ?? 0,
    total_moving_time_s: data.total_moving_time_s ?? 0,
    total_time_s: data.total_time_s ?? 0,
    total_activities: data.total_activities ?? 0,
    is_retired: data.is_retired ?? false,
    status: data.status ?? 'active',
    attributes: data.attributes ?? null,
  }
}

/** Normalize the submitted snapshot without mutating the draft or stored equipment. */
export function gearFormPayload(
  state: GearFormDraft,
  {
    gear,
    schema,
    scope,
    chosenType,
    showCustomSubType,
    hasSlots,
    attributes,
    defaultSportPredicates,
  }: {
    gear?: Gear | null
    schema: EffectiveGearSchema
    scope: GearCategoryScope
    chosenType: string
    showCustomSubType: boolean
    hasSlots: boolean
    attributes: Record<string, unknown>
    defaultSportPredicates: GearDefaultSportPredicate[]
  },
): Partial<Gear> {
  const sameType = gear?.type === state.type
  const payload: Partial<Gear> = {
    name: state.name.trim(),
    scope,
    sub_type: chosenType ? null : state.customTypeLabel.trim() || null,
    brand: state.brand.trim() || null,
    model: state.model.trim() || null,
    purchased_at: state.purchasedAt || null,
    applicable_sport_predicates: defaultSportPredicates,
    notes: state.notes.trim() || null,
    weight_g: state.weightG ?? null,
    modifiers: Object.fromEntries(
      Object.entries(scope === 'bike' ? state.modifiers : {}).filter(([, value]) => value === true),
    ),
  }
  if (!sameType) payload.type = chosenType || 'other'
  if (chosenType && (showCustomSubType || sameType)) payload.sub_type = state.subType.trim() || null
  if (!state.type && chosenType && !state.chosenCategory) payload.scope = gearTypeScope(schema, chosenType, null)
  if (!sameType || Object.keys(state.attributeEdits).length) {
    payload.attributes = attributesForSave(schema, chosenType, attributes, sameType ? gear?.attributes : undefined)
  }
  if (hasSlots && state.componentEdits) {
    payload.components = state.componentEdits.map(component =>
      component.id.startsWith(LOCAL_ID_PREFIX) ? { ...component, id: '' } : component,
    )
  }
  return payload
}
