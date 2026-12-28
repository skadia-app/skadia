import type { WorkshopLocation, WorkshopMetric, WorkshopRow } from '@/api/workshop'
import { readingMetrics } from '@/lib/gearUsageMetrics'
import { i18n } from '@/i18n/i18n'
import type { SupportedLanguage } from '@/i18n/languages'
import { localizeString } from '@/i18n/localizedString'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import {
  componentTypeLabel,
  gearSchemaLabel,
  gearTypeLabel,
  gearTypeScope,
  knownGearTypeLabel,
} from '@/lib/gearSchemaHelpers'
import type { GearCategoryScope } from '@/lib/gearSchemaTypes'
import type { LocalizedString, WorkshopSlot, WorkshopTemplate } from '@/lib/generatedGearSchema'
import { position as catalogPosition } from './catalog/model'
import { left, right } from './editor/bikePositions'
import { gearTemplate } from './editor/catalog'
import type { PartEditorIntent } from './editor/plan'

/** What a page can ask for a part: a change of the part editor, or one that opens another editor or variant. */
export type WorkshopPartIntent =
  PartEditorIntent | 'service' | 'interval' | 'backdate' | 'detach' | 'attach' | 'mount' | 'position'

interface WorkshopPartChangeOptions {
  /** The part type a swap starts with, e.g. a tube instead of sealant. */
  typeKey?: string
  /** The instant a past entry starts with instead of the page's. */
  at?: string
}

export type WorkshopPartChange = (
  intent: WorkshopPartIntent,
  row?: WorkshopRow,
  taskId?: string,
  options?: WorkshopPartChangeOptions,
) => void

export type WorkshopPartTaskState = 'upcoming' | 'warning' | 'due' | 'overdue' | 'unknown' | 'measurement'

export interface WorkshopPartTask {
  id: string
  label: string
  state: WorkshopPartTaskState
  kind?: 'maintenance' | 'measurement' | 'rotation'
  interval?: string
  detail?: string
  /** The estimated range, e.g. "around 3–10 May 2027, if usage stays the same". */
  when?: string
  ratio?: number
  onOpen?: () => void
}

export interface WorkshopPartMaintenance {
  tasks: readonly WorkshopPartTask[]
  hasRecurring?: boolean
}

export const partStatusLabels = {
  active: 'gearPages.status.active',
  stored: 'gearPages.status.stored',
  retired: 'gearPages.status.retired',
  unknown: 'gearPages.status.unknown',
  new: 'workshop.parts.status.new',
  mounted: 'workshop.parts.status.mounted',
  consumed: 'workshop.parts.status.consumed',
}

/** The name of a state from a record, also one this version does not know. */
export function statusLabel(state: string): string {
  return Object.hasOwn(partStatusLabels, state)
    ? partStatusLabels[state as keyof typeof partStatusLabels]
    : partStatusLabels.unknown
}

/** The name of a recorded operation by its kind, also of a kind this version does not know. */
export function operationKindLabel(kind: string): string[] {
  return [`workshop.changes.kinds.${kind}`, 'workshop.changes.kinds.other']
}

/** What a change applies to, also of a kind this version does not know. */
export function targetKindLabel(kind: string): string[] {
  return [`workshop.changes.targets.${kind}`, 'workshop.changes.targets.other']
}

/** Names where a part is; a part whose records only name equipment has an unclear mounting. */
export function partStateLabel(location: Pick<WorkshopLocation, 'state' | 'presumedGearId'>) {
  return location.presumedGearId ? 'workshop.review.unproven.place' : statusLabel(location.state)
}

const defaultMetrics: readonly WorkshopMetric[] = ['distance_m', 'elevation_gain_m', 'moving_time_s']

export function preferredPartMetrics(metrics?: readonly string[]): readonly WorkshopMetric[] {
  const valid = readingMetrics.filter(metric => metrics?.includes(metric))
  return valid.length ? valid : defaultMetrics
}

/** Scopes whose equipment travels the distance of an activity, unless its type says otherwise. */
const travelling: readonly string[] = ['bike', 'shoes', 'water'] satisfies GearCategoryScope[]

/** The readings of equipment, main one first. What measures no distance leads with its days of use and its uses. */
export function equipmentMetrics(schema: EffectiveGearSchema, typeKey: string, scope?: string) {
  const own = gearTemplate(schema, typeKey)?.metrics
  const travels = own ? own.includes('distance_m') : travelling.includes(gearTypeScope(schema, typeKey, scope))
  if (travels) return preferredPartMetrics(own)
  const lead: WorkshopMetric[] = ['use_days', 'activity_count']
  return [...lead, ...preferredPartMetrics(own ?? lead).filter(metric => !lead.includes(metric))]
}

/** The name of the type as it was recorded with the item. */
function recordedLabel({ identity }: Pick<WorkshopRow, 'identity'>, language: SupportedLanguage) {
  return gearSchemaLabel(
    { labelDe: identity?.labelDe ?? '', labels: identity?.labels as LocalizedString | undefined },
    language,
  )
}

export function partTypeLabel(schema: EffectiveGearSchema, row: WorkshopRow, language: SupportedLanguage) {
  return (
    recordedLabel(row, language) ||
    (componentTypeLabel(schema, row.typeKey, language) ?? i18n.t('workshop.parts.unknownType', { lng: language }))
  )
}

/** The type of equipment with the types above it; one the catalog no longer knows keeps its recorded name. */
export function equipmentTypeLabel(
  schema: EffectiveGearSchema,
  row: Pick<WorkshopRow, 'typeKey' | 'identity'>,
  language: SupportedLanguage,
) {
  return (
    knownGearTypeLabel(schema, row.typeKey, language) ||
    recordedLabel(row, language) ||
    gearTypeLabel(schema, row.typeKey, language)
  )
}

/**
 * The type of a piece of equipment or a part from older records. Equipment kept as a part carries a part type; a text
 * the catalog does not know stays as it was written.
 */
export function recordedTypeLabel(schema: EffectiveGearSchema, row: WorkshopRow, language: SupportedLanguage) {
  const label = row.target.kind === 'part' ? componentTypeLabel : knownGearTypeLabel
  return label(schema, row.typeKey, language) ?? row.typeKey
}

/** The position on the equipment that a position of an assembly takes where the assembly sits, e.g. its rotor. */
function projectedPosition(schema: EffectiveGearSchema, assemblyPosition: string | undefined, position: string) {
  if (!assemblyPosition) return undefined
  for (const template of schema.templates ?? []) {
    const outer = template.slots?.find(slot => slot.key === assemblyPosition)?.projects?.[position]
    if (outer) return outer
  }
  return undefined
}

/** The name of a bike position independent of the immediate carrier's layout. */
export function bikePositionLabel(position: string | undefined, language: SupportedLanguage): string | undefined {
  switch (position) {
    case left:
    case right:
    case 'crank_arms':
    case 'bottom_bracket':
      return i18n.t(`workshop.bike.positions.${position}`, { lng: language })
  }
}

function bikeSideLabel(position: string, language: SupportedLanguage) {
  return position === left || position === right ? bikePositionLabel(position, language) : undefined
}

/** Prefer applied layouts, then catalog layouts, then names for stored free positions. */
export function knownPositionLabel(
  position: string,
  template: WorkshopTemplate | WorkshopTemplate[] | undefined,
  language: SupportedLanguage,
  schema?: EffectiveGearSchema,
): string | undefined {
  const applied = Array.isArray(template) ? template : template ? [template] : []
  if (!schema)
    return (
      localizeString(applied[0]?.slots.find(slot => slot.key === position)?.labels, language) ||
      bikeSideLabel(position, language)
    )
  for (const templates of [applied, schema.templates ?? []]) {
    for (const item of templates) {
      const slot = item.slots?.find(s => s.key === position)
      const label = slot && catalogPosition(slot, schema, language)
      if (label) return label
    }
    // A position on an assembly, e.g. the rotor of the rear wheel, is named by the assembly's own layout.
    for (const holder of templates.flatMap(item => item.slots ?? [])) {
      const inner = Object.entries(holder.projects ?? {}).find(([, outer]) => outer === position)?.[0]
      const slot =
        inner && schema.templates?.find(item => item.key === holder.template)?.slots?.find(s => s.key === inner)
      const part = slot && catalogPosition(slot, schema, language)
      if (!part) continue
      const end = /_(front|rear)$/.exec(position)?.[1]
      return end
        ? i18n.t(`workshop.parts.positions.${end}`, { part, lng: language, interpolation: { escapeValue: false } })
        : `${catalogPosition(holder, schema, language)} · ${part}`
    }
  }
  // These free keys have part names but no slots. Adding slots would change mounting rules.
  if (['crank_arms', 'shift_lever', 'bottom_bracket'].includes(position))
    return componentTypeLabel(schema, `bike.${position}`, language)
  return bikeSideLabel(position, language)
}

/** Names a position; one a user typed stays as it is, while an unknown code is not shown. */
export function partPositionLabel(
  position: string | undefined,
  template: WorkshopTemplate | undefined,
  language: SupportedLanguage,
  schema?: EffectiveGearSchema,
) {
  if (!position) return ''
  return (
    knownPositionLabel(position, template, language, schema) ??
    (/^[a-z0-9]+([_.][a-z0-9]+)+$/.test(position)
      ? i18n.t('workshop.parts.positions.unknown', { lng: language })
      : position)
  )
}

/** Show a recorded bike position alongside the local place when it has its own name. */
export function bikeMountPositionLabel(
  { slot, bikePosition }: Pick<WorkshopLocation, 'slot' | 'bikePosition'>,
  template: WorkshopTemplate | undefined,
  language: SupportedLanguage,
  schema: EffectiveGearSchema,
  unknownSide = false,
) {
  const bike = bikePositionLabel(bikePosition, language)
  const local = slot && partPositionLabel(slot, template, language, schema)
  if (!bike) {
    const side = unknownSide ? i18n.t('workshop.bike.unknownSide', { lng: language }) : undefined
    return [local, side].filter(Boolean).join(' · ')
  }
  const applied = template?.slots.some(place => place.key === slot)
  return local && local !== bike && (slot !== bikePosition || applied) ? `${local} · ${bike}` : bike
}

/** Names a position offered on equipment or an assembly, e.g. "Brake rotor, front" for the rotor of a front wheel. */
export function slotLabel(
  schema: EffectiveGearSchema,
  slot: WorkshopSlot,
  language: SupportedLanguage,
  assemblyPosition?: string,
) {
  const outer = projectedPosition(schema, assemblyPosition, slot.key)
  return (
    (outer && knownPositionLabel(outer, undefined, language, schema)) ||
    localizeString(slot.labels, language) ||
    knownPositionLabel(slot.key, undefined, language, schema) ||
    catalogPosition(slot, schema, language) ||
    partPositionLabel(slot.key, undefined, language, schema)
  )
}

export function partActivityHref(activityId: string) {
  return `/activities/${encodeURIComponent(activityId)}`
}
