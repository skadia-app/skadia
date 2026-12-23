import type { WorkshopChange } from '@/api/workshop'

export type EquipmentChange = WorkshopChange<object>

export interface EquipmentTime {
  at: string
  anchor?: { activityId: string; boundary: 'start' | 'end' }
  beforeId?: string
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

export class EquipmentError extends Error {
  constructor(
    public readonly code: EquipmentErrorCode,
    public readonly detail?: string,
  ) {
    super(code)
  }
}
