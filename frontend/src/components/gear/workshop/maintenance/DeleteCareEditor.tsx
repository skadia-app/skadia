import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { parseLegacyId } from '../legacyReference'
import { editTargetOf, serviceForEdit } from '../operationEdit'
import type { RemovedCare } from './careDependents'
import { cancelCare, deletableEvent, eventLegacy } from './commands'
import { CareForm, mutedClass } from '../controls'
import type { CareChange, CareEditor, MaintenanceProps } from './types'
import type { CareEditorRecords } from './useCareEditorRecords'
import { useDependentCare } from './useDependentCare'

type Deletion = Extract<CareEditor, { kind: `delete${string}` }>

interface Props extends Pick<MaintenanceProps, 'renderCostFields'>, Pick<CareEditorRecords, 'care' | 'operation'> {
  editor: Deletion
  onReview: (changes: CareChange[]) => void
  onClose: () => void
}

export function DeleteCareEditor({ editor, care, operation, renderCostFields, onReview, onClose }: Props) {
  const { t } = useTranslation()
  const [costChanges, setCostChanges] = useState<CareChange[] | null>([])
  const [at] = useState(() => new Date().toISOString())
  const removed: RemovedCare = {
    tasks: editor.kind === 'deleteTask' ? [editor.task] : [],
    series: editor.kind === 'deleteSeries' ? [editor.series] : [],
  }
  const { settled, fields } = useDependentCare({ removed, records: care, at })
  const removal = removeEntry(editor, at, operation)
  const removedWork = editor.kind === 'deleteEvent' ? [editor.event] : (settled?.removedWork ?? [])
  const costs = removedWork.length ? costChanges : []
  const problem = settled?.fixed.length
    ? t('workshop.care.dependents.fixed')
    : !removal
      ? t('workshop.history.correction.readOnly')
      : !costs
        ? t('workshop.care.problems.bookings')
        : undefined

  return (
    <CareForm
      destructive
      problem={problem}
      onClose={onClose}
      onSubmit={submit => {
        submit.preventDefault()
        if (problem || !removal || !costs) return
        onReview([removal, ...(settled?.changes ?? []), ...costs])
      }}
    >
      <p className={mutedClass}>{t(`workshop.care.delete.${editor.kind}`)}</p>
      {fields}
      {removedWork.length > 0 &&
        renderCostFields?.({
          action: 'delete',
          at,
          removed: removedWork.map(event => ({ id: event.id, reverseOnly: !deletableEvent(event) })),
          setChanges: setCostChanges,
        })}
    </CareForm>
  )
}

function removeEntry(editor: Deletion, at: string, operation: Props['operation']) {
  const target = operation ? editTargetOf(operation) : editor.target
  const legacy = serviceForEdit(operation)?.legacy
  switch (editor.kind) {
    case 'deleteTask':
      return cancelCare(target, at, editor.task.operationId, legacy ?? parseLegacyId(editor.task.id))
    case 'deleteEvent':
      return cancelCare(target, at, editor.event.operationId, legacy ?? eventLegacy(editor.event))
    case 'deleteSeries':
      return cancelCare(target, at, editor.series.operationId)
    case 'deletePoint':
      return cancelCare(target, at, editor.point.operationId)
  }
}
