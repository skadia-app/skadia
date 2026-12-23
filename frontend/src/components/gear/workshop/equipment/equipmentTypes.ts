import type { ReactNode } from 'react'
import type { Gear, GearStatus } from '@/api/types'
import type { WorkshopChange, WorkshopRow } from '@/api/workshop'
import type { CounterMetric } from '@/lib/gearUsageMetrics'
import type { GearFormDraft } from '@/components/GearForm'
import type { GearCategoryScope } from '@/lib/gearSchemaTypes'

export type EquipmentIntent = 'create' | 'edit' | 'status' | 'opening' | 'sports' | 'geometry' | 'zone'
/** What opens once new equipment is saved: a template to apply to it, or building one from other equipment. */
export type EquipmentFollowUp = { kind: 'template'; key: string } | { kind: 'capture' }

/** The first task of new equipment, e.g. the distance a pair of shoes should last. */
export interface EquipmentFirstTask {
  name: string
  metric: 'distance_m' | 'elapsed_days'
  limit: number
  zone: string
  oneOff?: boolean
}
export type EquipmentChange = WorkshopChange<object>

export interface EquipmentTime {
  at: string
  anchor?: { activityId: string; boundary: 'start' | 'end' }
  beforeId?: string
}

export interface EquipmentOpeningValue {
  metric: CounterMetric
  value: number
  estimated?: boolean
}

export interface EquipmentReviewContext {
  gearRef?: string
  followUp?: EquipmentFollowUp
  storedParts?: readonly string[]
}

export interface EquipmentEditorProps {
  intent: EquipmentIntent
  gear?: Gear
  row?: WorkshopRow
  categoryScope?: GearCategoryScope
  status?: GearStatus
  /** Entries of the original form to continue with. */
  draft?: GearFormDraft
  at?: string
  anchor?: EquipmentTime['anchor']
  beforeId?: string
  zone?: string
  /** Equipment of the account; a template can be created from it. */
  equipment?: readonly WorkshopRow[]
  /** The parts on the equipment at the time of the change, once they are known. */
  mounted?: { parts: readonly WorkshopRow[]; pending: boolean }
  renderTime?: () => ReactNode
  onReview: (changes: readonly EquipmentChange[], context?: EquipmentReviewContext) => void
  onClose: () => void
  onClassify?: () => void
}

export type EquipmentErrorCode =
  | 'invalidTime'
  | 'missingEquipment'
  | 'classification'
  | 'unknownType'
  | 'templateUnavailable'
  | 'invalidMetadata'
  | 'invalidCodes'
  | 'invalidLinks'
  | 'unknownPartType'
  | 'componentCost'
  | 'openingValues'
  | 'firstTask'

export class EquipmentError extends Error {
  constructor(
    public readonly code: EquipmentErrorCode,
    public readonly detail?: string,
  ) {
    super(code)
  }
}
