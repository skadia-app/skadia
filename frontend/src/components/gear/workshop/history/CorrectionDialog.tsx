import { useTranslation } from 'react-i18next'
import type { WorkshopOperation } from '@/api/workshop'
import { CareForm, mutedClass } from '../controls'
import { HistoryOperationFacts, historyTargetName } from './HistoryFacts'
import { cancelHistory, historyEditability, mountedParts } from './historyModel'
import type { WorkshopHistoryProps } from './types'
import { WorkshopDialog } from '../WorkshopDialog'

interface Props
  extends Pick<
    WorkshopHistoryProps,
    | 'rows'
    | 'zone'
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
  operation: WorkshopOperation
  onClose: () => void
}

export function CorrectionDialog({ operation, onClose, ...props }: Props) {
  const { t } = useTranslation()
  const remaining = mountedParts([operation])
  function problem() {
    if (historyEditability(operation) === 'recorded') return t('workshop.history.correction.readOnly')
    if (props.editorReady === false) return t('workshop.history.correction.loading')
  }

  function submit() {
    if (problem()) return
    const change = cancelHistory(operation, new Date().toISOString(), props.serviceEvents)
    if (change) props.onReview([change], onClose)
  }

  return (
    <WorkshopDialog title={t('workshop.history.correction.cancelTitle')} maxWidth="max-w-2xl" onClose={onClose}>
      <div className="border-b border-neutral-200 pb-2 dark:border-neutral-700">
        <HistoryOperationFacts operation={operation} {...props} />
      </div>
      <CareForm
        destructive
        problem={problem()}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          submit()
        }}
      >
        <p className={mutedClass}>{t('workshop.history.correction.cancelHelp')}</p>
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
