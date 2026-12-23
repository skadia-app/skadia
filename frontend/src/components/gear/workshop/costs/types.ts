import type { GearDocument } from '@/api/types'
import type {
  WorkshopChange,
  WorkshopQuery,
  WorkshopRef,
  WorkshopRow,
  WorkshopTarget,
  LegacyReference,
  ServiceEvent,
  CostPosting,
  CostReceipt,
  CostState,
  WorkshopCostView,
} from '@/api/workshop'

export type CostCancellation = 'keep' | 'reverse'

export interface CostEntry extends Omit<CostPosting, 'id' | 'target' | 'at' | 'sourceIds' | 'state'> {
  state: Exclude<CostState, 'ambiguous'>
  legacy?: LegacyReference
  legacyServiceId?: string
}

export interface CostPayload {
  posting?: CostEntry
  receipt?: Omit<CostReceipt, 'ambiguous'>
  decision?: { postingId: string; action: CostCancellation }
  duplicate?: { canonicalId: string; duplicateId: string }
}

export interface CostChange
  extends WorkshopChange<{ cost: CostPayload; anchor?: { activityId: string; boundary: 'start' | 'end' } }> {
  ref?: string
}

export type CostRow = Pick<WorkshopRow, 'target' | 'name'> &
  Partial<Pick<WorkshopRow, 'typeKey' | 'number' | 'today' | 'brand' | 'model'>>
export type CostQuerySelection = Pick<
  WorkshopQuery,
  'gear' | 'part' | 'from' | 'through' | 'secondFrom' | 'secondThrough' | 'position'
>

interface CostViewProps {
  costs?: WorkshopCostView | null
  rows: readonly CostRow[]
  zone: string
  query: CostQuerySelection
  onTargetSelect?: (target: WorkshopTarget) => void
}

export interface WorkshopCostsProps extends CostViewProps {
  /** The costs are being read; without them and without this nothing is said about bookings. */
  pending?: boolean
  allCosts?: WorkshopCostView | null
  /** A posting to highlight and bring into view, e.g. one a review case links to. */
  focus?: string
  documents?: readonly GearDocument[]
  events?: readonly ServiceEvent[] | null
  onReview: (changes: CostChange[], onCommitted: () => void) => void
}

export interface WorkshopComparisonsProps extends Omit<CostViewProps, 'costs'> {
  /** Takes away the position of the query, which limits every comparison. */
  onPositionClear?: () => void
}

export interface PartCostContext {
  target: WorkshopRef
  at: string
  setChanges: (changes: CostChange[] | null) => void
}
