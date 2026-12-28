import type { ReactNode } from 'react'
import type {
  WorkshopChange,
  WorkshopEvidence,
  WorkshopInterval,
  WorkshopIssue,
  WorkshopLegacyConflict,
  WorkshopOperation,
  WorkshopRow,
  WorkshopTarget,
  WorkshopView,
  CostReceipt,
  WorkshopCostView,
  SeriesDefinition,
  ServiceEvent,
  ServicePoint,
  ServiceSeries,
  ServiceTask,
} from '@/api/workshop'
import type { TimelineSection } from '../timelineLanes'
import type { ChangeTimeActivity } from '../changeTimeValue'
import type { CareRecords } from '../maintenance/careDependents'

/** The tasks and series of the account and every entry that can depend on them. */
export interface RemovableCare extends CareRecords {
  tasks: readonly ServiceTask[]
  series: readonly ServiceSeries[]
}

export type HistoryChange = WorkshopChange<object> & { ref?: string }
export interface HistoryEdit {
  operation: WorkshopOperation
  mode: 'correct' | 'cancel'
  useCurrentAnchor?: boolean
}

export type HistorySection = 'operations' | 'intervals' | 'evidence' | 'audit'
export type HistoryRow = Pick<WorkshopRow, 'target' | 'name'> &
  Partial<Pick<WorkshopRow, 'number' | 'typeKey' | 'at' | 'today' | 'identity' | 'definition' | 'attributes'>>

type HistoryView = Partial<
  Pick<
    WorkshopView,
    | 'operations'
    | 'revision'
    | 'exchanges'
    | 'batches'
    | 'priorIdentities'
    | 'cancelled'
    | 'intervals'
    | 'evidence'
    | 'anchorIssues'
    | 'range'
    | 'asOf'
    | 'now'
    | 'takenOverAt'
    | 'counts'
    | 'gear'
    | 'part'
    | 'items'
    | 'legacyConflicts'
    | 'intervalTotals'
  >
> & { audit?: WorkshopOperation[] | null }

export interface RetroactiveContext {
  target?: WorkshopTarget
  /** The past instant shown; without it the user names one. */
  at?: string
  interval?: WorkshopInterval
  sourceOperation?: WorkshopOperation
  anchor?: { activityId: string; boundary: 'start' | 'end' }
}

export interface HistoryIntervalContext {
  interval: WorkshopInterval
  whole: boolean
}

interface HistoryTimelineContext {
  intervals: readonly WorkshopInterval[]
  selected?: WorkshopInterval
  onSelect: (interval: WorkshopInterval) => void
  /** The page's list of the given sections, as the alternative to the chart. */
  renderList: (intervals: readonly TimelineSection[]) => ReactNode
}

export interface HistoryPostingContext {
  operation: WorkshopOperation
  onReview: (changes: HistoryChange[]) => void
  onClose: () => void
}

export interface WorkshopHistoryProps {
  rows: readonly HistoryRow[]
  zone: string
  view: HistoryView
  operations?: readonly WorkshopOperation[] | null
  audit?: readonly WorkshopOperation[] | null
  intervals?: readonly WorkshopInterval[] | null
  evidence?: readonly WorkshopEvidence[] | null
  legacyConflicts?: readonly WorkshopLegacyConflict[] | null
  anchorIssues?: readonly WorkshopIssue[] | null
  correctionAnchorIssues?: readonly WorkshopIssue[]
  activities?: readonly ChangeTimeActivity[]
  orderOperations?: readonly WorkshopOperation[]
  operationBatches?: WorkshopView['batches']
  serviceEvents?: readonly ServiceEvent[] | null
  taskNames?: Readonly<Record<string, string>>
  /** Maintenance taken over from older records that has no operation yet; listed among the operations. */
  legacyServices?: readonly ServiceEvent[]
  servicePoints?: readonly ServicePoint[] | null
  costs?: WorkshopCostView | null
  historicalTarget?: WorkshopTarget
  section?: HistorySection
  /** Shown above the section, e.g. the choice of what it lists. */
  sectionLead?: ReactNode
  sectionPlaceholder?: ReactNode
  sectionState?: ReactNode
  detailState?: ReactNode
  detailAfter?: ReactNode
  editorReadState?: ReactNode
  editorReady?: boolean
  focusId?: string
  onAuditFocus?: (id: string) => void
  /** Opens an entry of the history that is not among the loaded ones. */
  onOperationFocus?: (id: string) => void
  onEditingChange?: (editor: HistoryEdit | null) => void
  /** Says what a cancellation depends on: bookings, and the entries of a removed task or series. */
  onNeedCancellationContext?: (bookings: boolean, care: boolean, taskNames: boolean) => void
  /** What was recorded in the account, once a cancellation asked for it. */
  careRecords?: RemovableCare
  onIntervalClose?: () => void
  onServiceCosts?: (operation: WorkshopOperation) => void
  onSectionChange?: (section: HistorySection) => void
  onReview: (changes: HistoryChange[], onCommitted: () => void, revision?: string) => void
  onTargetSelect?: (target: WorkshopTarget) => void
  /** Opens the place where a history entry under review is resolved. */
  onLegacyConflict?: (conflict: WorkshopLegacyConflict) => void
  onActivitySelect?: (activityId: string) => void
  onSnapshot?: (at: string) => void
  onRetroactive?: (context: RetroactiveContext) => void
  onIntervalSelect?: (context: HistoryIntervalContext) => void
  onLoadMore?: (section: HistorySection) => void
  hasMore?: Partial<Record<HistorySection, boolean>>
  loadingMore?: Partial<Record<HistorySection, boolean>>
  targetLabel?: (target: WorkshopTarget) => string | undefined
  activityLabel?: (id: string) => string | undefined
  positionLabel?: (key: string) => string | undefined
  /** Receipts the shown cost entries refer to: their names and whether they were deleted. */
  receipts?: readonly CostReceipt[] | null
  /** The measurement series of the shown readings by id: their names and units. */
  measurementSeries?: Readonly<Record<string, SeriesDefinition>>
  /** The snapshot instant the person chose; without one, nothing is labelled as mounted at the snapshot. */
  snapshot?: string
  renderTimeline?: (context: HistoryTimelineContext) => ReactNode
  renderEvidence?: (context?: HistoryIntervalContext) => ReactNode
  /** Corrects a booking; without it only its time can be corrected. */
  renderPostingCorrection?: (context: HistoryPostingContext) => ReactNode
}
