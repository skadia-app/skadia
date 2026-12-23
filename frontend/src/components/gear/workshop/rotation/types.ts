import type {
  WorkshopChange,
  WorkshopOperation,
  WorkshopTarget,
  RotationGroup,
  RotationView,
  WorkshopPreview,
  WorkshopRow,
} from '@/api/workshop'
import type { RotationMetric } from '@/lib/gearUsageMetrics'

export type { RotationMetric }

export interface RotationMeasureOptions {
  key: string
  unit: '%'
  direction: 'increasing'
  seriesId?: string
  limit?: number
}

interface RotationNewPartContext {
  gearId: string
  position: string
  rotationId?: string
}

export interface RotationProps {
  gear: WorkshopRow
  /** Every part and all equipment of the account; equipment names where a part is. */
  inventory: readonly WorkshopRow[]
  /** The inventory is still loading. */
  loading?: boolean
  rotations: readonly RotationView[]
  zone?: string
  focusId?: string
  showTitle?: boolean
  readOnly?: boolean
  /** Opens the preview; `onCommitted` runs once the change is saved, not when the preview is left. */
  onReview: (changes: readonly WorkshopChange<object>[], onCommitted?: () => void) => void
  onNewPart?: (typeKey: string, context: RotationNewPartContext) => void
  onMeasure?: (target: WorkshopTarget, options: RotationMeasureOptions) => void
  onPart?: (id: string) => void
}

export interface RotationImpactProps {
  operations: readonly WorkshopOperation[] | null | undefined
  rotations?: readonly RotationView[]
  inventory?: readonly WorkshopRow[]
  references?: Readonly<Record<string, WorkshopTarget>>
  /** Names the preview sends for what is not among the rows. */
  names?: WorkshopPreview['names']
  onEnroll?: (change: WorkshopChange<object>) => void
}

export type RotationMutation =
  | { kind: 'create' | 'set'; group: Omit<RotationGroup, 'createdAt'> }
  | { kind: 'dissolve'; group: Pick<RotationGroup, 'id' | 'legacy'> }
  /** Leaves a point from the takeover as it is. */
  | { kind: 'dismiss'; point: { kind: string; id: string; code: string } }
