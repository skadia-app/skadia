import type { WorkshopChange } from '@/api/workshop'
import type { CounterMetric } from '@/lib/gearUsageMetrics'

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

export type EquipmentErrorCode =
  | 'invalidTime'
  | 'missingEquipment'
  | 'classification'
  | 'unknownType'
  | 'templateUnavailable'
  | 'invalidMetadata'
  | 'invalidCodes'
  | 'invalidLinks'
  | 'openingValues'

export class EquipmentError extends Error {
  constructor(
    public readonly code: EquipmentErrorCode,
    public readonly detail?: string,
  ) {
    super(code)
  }
}
