import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation } from '@/api/workshop'
import { useGearSchema } from '@/lib/gearSchema'
import type { ChangeTimeContext } from '../changeTimeValue'
import { setSizeOf } from '../editor/workRules'
import { CareForm, mutedClass } from '../controls'
import { CorrectionFields, resolvedCorrection, startCorrection } from './CorrectionFields'
import { HistoryOperationFacts, historyTargetName } from './HistoryFacts'
import { cancelHistory, correctHistory, historyEditability, mountedParts } from './historyModel'
import type { HistoryEdit, WorkshopHistoryProps } from './types'
import { WorkshopDialog } from '../WorkshopDialog'

interface Props
  extends Pick<
    WorkshopHistoryProps,
    | 'rows'
    | 'zone'
    | 'activities'
    | 'orderOperations'
    | 'serviceEvents'
    | 'targetLabel'
    | 'positionLabel'
    | 'onTargetSelect'
    | 'onActivitySelect'
    | 'activityLabel'
    | 'measurementSeries'
    | 'onReview'
    | 'editorReadState'
    | 'editorReady'
  > {
  editor: HistoryEdit
  operations: readonly WorkshopOperation[]
  onClose: () => void
}

export function CorrectionDialog({ editor, operations, onClose, ...props }: Props) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  const { operation, mode } = editor
  const [draft, setDraft] = useState(() => startCorrection(operation))
  const context: ChangeTimeContext = {
    zone: props.zone,
    activities: props.activities,
    operations: (props.orderOperations ?? operations).filter(item => item.id !== operation.id),
  }
  const setSizes = (partId: string) => {
    const row = props.rows.find(item => item.target.kind === 'part' && item.target.id === partId)
    return row?.typeKey ? setSizeOf(schema, { ...row, typeKey: row.typeKey }) : undefined
  }
  const resolve = (now?: Date) => resolvedCorrection(operation, draft, context, setSizes, now)
  const remaining = mode === 'cancel' ? mountedParts([operation]) : []
  const editable = historyEditability(operation)
  function problem() {
    if (editable === 'recorded') return t('workshop.history.correction.readOnly')
    if (mode === 'correct' && editable !== 'editable') return t('workshop.history.correction.specialized')
    if (props.editorReady === false) return t('workshop.history.correction.loading')
    const wrong = mode === 'correct' ? resolve().problem : undefined
    if (wrong) return t(wrong)
  }

  function submit() {
    if (problem()) return
    const now = new Date()
    if (mode === 'cancel') {
      const change = cancelHistory(operation, now.toISOString(), props.serviceEvents)
      if (change) props.onReview([change], onClose)
      return
    }
    const resolved = resolve(now)
    if (resolved.problem !== undefined) return
    props.onReview([correctHistory(operation, resolved.time, resolved.data)], onClose)
  }

  return (
    <WorkshopDialog
      title={t(mode === 'cancel' ? 'workshop.history.correction.cancelTitle' : 'workshop.history.correction.editTitle')}
      maxWidth="max-w-2xl"
      onClose={onClose}
    >
      <div className="border-b border-neutral-200 pb-2 dark:border-neutral-700">
        <HistoryOperationFacts operation={operation} {...props} />
      </div>
      <CareForm
        destructive={mode === 'cancel'}
        problem={problem()}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          submit()
        }}
      >
        {mode === 'correct' && editable === 'editable' && (
          <CorrectionFields
            operation={operation}
            draft={draft}
            update={setDraft}
            context={context}
            setSizes={setSizes}
            {...props}
          />
        )}
        {mode === 'cancel' && <p className={mutedClass}>{t('workshop.history.correction.cancelHelp')}</p>}
        {remaining.length > 0 && (
          <p className="text-sm">
            {remaining.length > 1
              ? t('workshop.history.correction.remainAll', { count: remaining.length })
              : t('workshop.history.correction.remains', {
                  name: historyTargetName({ kind: 'part', id: remaining[0] }, props.rows, props.targetLabel, t),
                })}
          </p>
        )}
        {props.editorReadState}
      </CareForm>
    </WorkshopDialog>
  )
}
