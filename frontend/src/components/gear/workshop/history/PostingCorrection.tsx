import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation } from '@/api/workshop'
import { useGearDocuments } from '../../useDocuments'
import type { ChangeTimeActivity } from '../changeTimeValue'
import { mutedClass } from '../controls'
import { useCostInputs } from '../costs/CostAttachments'
import { CostNames } from '../costs/costNames'
import { PostingEditor } from '../costs/PostingEditor'
import type { CostRow } from '../costs/types'
import { LoadFailed, Loading } from '../readState'
import { useRecords } from '../useRecords'
import type { HistoryPostingContext } from './types'

interface Props extends HistoryPostingContext {
  rows: readonly CostRow[]
  zone: string
  activities?: readonly ChangeTimeActivity[]
  /** Every entry of the history, for the order at the same time. */
  operations?: readonly WorkshopOperation[]
}

/** Corrects a booking of the history with everything it records, as its editor among the costs does. */
export function PostingCorrection({ operation, rows, zone, activities, operations, onReview, onClose }: Props) {
  const { t } = useTranslation()
  const { costs, onRetryCosts } = useCostInputs()
  const events = useRecords({ view: 'history', section: 'events' }, true, true)
  const posting = costs?.postings?.find(item => costs.operations?.[item.id] === operation.id)
  const gearId = posting?.payerGearId ?? (posting?.target?.kind === 'gear' ? posting.target.id : '')
  const documents = useGearDocuments(gearId)
  const names = useMemo(() => new Map(Object.entries(costs?.names ?? {})), [costs])
  if (onRetryCosts || events.failed)
    return (
      <LoadFailed
        onRetry={() => {
          onRetryCosts?.()
          if (events.failed) void events.retry()
        }}
      />
    )
  if (!costs || events.pending) return <Loading />
  if (!posting)
    return (
      <p role="alert" className={mutedClass}>
        {t('workshop.history.route.missing')}
      </p>
    )
  return (
    <CostNames value={names}>
      <PostingEditor
        rows={rows}
        costs={costs}
        query={{}}
        zone={zone}
        events={events.view?.events}
        documents={documents.data}
        activities={activities}
        operations={operations}
        posting={posting}
        onReview={onReview}
        onClose={onClose}
      />
    </CostNames>
  )
}
