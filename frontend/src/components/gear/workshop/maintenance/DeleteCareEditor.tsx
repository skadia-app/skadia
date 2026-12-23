import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { parseLegacyId } from '../legacyReference'
import type { RemovedCare } from './careDependents'
import { cancelCare, deletableEvent, eventLegacy } from './commands'
import { CareForm, mutedClass } from '../controls'
import type { CareChange, CareEditor, MaintenanceProps } from './types'
import type { CareEditorRecords } from './useCareEditorRecords'
import { useDependentCare } from './useDependentCare'

type Deletion = Extract<CareEditor, { kind: `delete${string}` }>

interface Props extends Pick<MaintenanceProps, 'renderCostFields'>, Pick<CareEditorRecords, 'care'> {
  editor: Deletion
  onReview: (changes: CareChange[]) => void
  onClose: () => void
}

export function DeleteCareEditor({ editor, care, renderCostFields, onReview, onClose }: Props) {
  const { t } = useTranslation()
  const [costChanges, setCostChanges] = useState<CareChange[] | null>([])
  const [at] = useState(() => new Date().toISOString())
  const { target } = editor
  const removed: RemovedCare = {
    tasks: editor.kind === 'deleteTask' ? [editor.task] : [],
    series: editor.kind === 'deleteSeries' ? [editor.series] : [],
  }
  const { settled, fields } = useDependentCare({ removed, records: care, at })
  let removal: CareChange | undefined
  switch (editor.kind) {
    case 'deleteTask':
      removal = cancelCare(target, at, editor.task.operationId, parseLegacyId(editor.task.id))
      break
    case 'deleteEvent':
      removal = cancelCare(target, at, editor.event.operationId, eventLegacy(editor.event))
      break
    case 'deleteSeries':
      removal = cancelCare(target, at, editor.series.operationId)
      break
    case 'deletePoint':
      removal = cancelCare(target, at, editor.point.operationId)
      break
  }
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
