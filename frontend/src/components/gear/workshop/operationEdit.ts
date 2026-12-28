import type { ServicePayload, WorkshopOperation } from '@/api/workshop'

export function editTargetOf(operation: WorkshopOperation) {
  return operation.editTarget ?? operation.target
}

export function editDataOf(operation: WorkshopOperation) {
  return operation.editData === undefined ? operation.data : operation.editData
}

export function isActiveShareMetric(operation: WorkshopOperation, metric: string) {
  return operation.activeShareMetrics?.includes(metric) ?? true
}

export function serviceForEdit(operation?: WorkshopOperation) {
  return (operation && editDataOf(operation)?.service) as ServicePayload | undefined
}

/** Present the effective version to a form while keeping the journal identity and ordering. */
export function operationForEdit(operation: WorkshopOperation): WorkshopOperation {
  if (operation.editTarget === undefined && operation.editData === undefined) return operation
  const { editTarget: _target, editData: _data, ...recorded } = operation
  return { ...recorded, target: editTargetOf(operation), data: editDataOf(operation) }
}
