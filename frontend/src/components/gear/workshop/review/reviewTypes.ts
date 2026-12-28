import type {
  WorkshopChange,
  WorkshopMetric,
  WorkshopPreview,
  WorkshopSpan,
  WorkshopView,
  WorkshopRow,
} from '@/api/workshop'

export type ReviewChange = WorkshopChange<object>

/**
 * Opens the preview of the changes. The editor they come from stays open beneath it, so that going back keeps its
 * inputs; it closes when the change is saved.
 */
export type ReviewStart = (changes: readonly ReviewChange[], onCommitted?: () => void) => void

export interface ReviewLinks {
  onGear?: (id: string) => void
  onPart?: (id: string) => void
  onActivity?: (id: string) => void
  onRules?: (id?: string) => void
  onDocuments?: () => void
  onHistory?: (kind: 'gear' | 'part', id: string, operationId?: string) => void
  /** Opens the bookings of equipment, with the given posting highlighted. */
  onBookings?: (gearId: string, postingId?: string) => void
  /** Opens the parts of equipment that still lack a position. */
  onUnplaced?: (gearId: string) => void
  /** Opens the maintenance tasks of equipment or of the account, with the given task highlighted. */
  onTask?: (gearId?: string, taskId?: string) => void
}

export interface ReviewCenterProps extends ReviewLinks {
  view?: WorkshopView
  /** The complete inventory, when the page loads it anyway; otherwise the center pages it itself. */
  inventory?: readonly WorkshopRow[]
  onReview: ReviewStart
  /** The page lists further cases below, such as possible duplicates. */
  moreCases?: boolean
  /** Opens the editor of the time zone the workshop counts days in. */
  onChangeZone?: () => void
}

export interface ReviewImpactProps extends ReviewLinks {
  preview: WorkshopPreview
  changes?: readonly ReviewChange[]
  onAmend?: (changes: readonly ReviewChange[]) => void
  inventory?: readonly WorkshopRow[]
  zone?: string
}

export interface ReviewMount {
  gearId: string
  /** The assembly that holds the part instead of the equipment itself. */
  parentId?: string
  slot: string
  bikePosition?: string
  from: string
  until?: string
}

type ReviewReference = { kind: string; id: string }

export interface ReviewConversionEvent {
  record: ReviewReference
  kind: string
  target: ReviewReference
  at?: string
  key?: string
  amount?: string
  hundredths?: number
  currency?: string
  payerGearId?: string
  documentIds?: readonly string[]
}

export interface ReviewEventChoice {
  source: ReviewReference
  target: ReviewReference
  decision: 'same' | 'separate'
}

export interface ReviewConversionInput {
  action: 'keep' | 'convert' | 'link'
  typeKey?: string
  partId?: string
  confirmIdentity?: boolean
  openingChoices?: Partial<Record<WorkshopMetric, 'source' | 'target'>>
  additionalActivities?: readonly string[]
  replacedMounts?: readonly WorkshopSpan[]
  childIds?: readonly string[]
  eventChoices?: readonly ReviewEventChoice[]
}

export interface ReviewConversion extends ReviewConversionInput {
  sourceGearId: string
  sourceTypeKey: string
  scope?: string
  assignments?: readonly {
    activityId: string
    roleKey: string
    distanceMOverride?: number
    movingTimeSOverride?: number
  }[]
  documentIds?: readonly string[]
}
