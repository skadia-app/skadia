import type { ReactNode } from 'react'
import type {
  WorkshopChange,
  WorkshopIdentity,
  WorkshopLocation,
  WorkshopTarget,
  WorkshopTotals,
  NoticeFilter,
  CareSection,
  SeriesDefinition,
  ServicePoint,
  ServiceEvent,
  ServiceSeries,
  ServiceTask,
  Notice,
  NoticePage,
  WorkshopCare,
} from '@/api/workshop'
import type { ChangeTimeContext } from '../changeTimeValue'

export type CareTab = 'tasks' | 'measurements' | 'log'
export type CareView = CareTab | 'rotation'

export interface CareRow {
  target: WorkshopTarget
  name: string
  number?: number
  typeKey?: string
  definition?: WorkshopIdentity['definition']
  today?: Pick<WorkshopLocation, 'state' | 'gearState' | 'gearId' | 'presumedGearId' | 'position'> &
    Partial<Pick<WorkshopLocation, 'reminders'>>
  lifetime?: WorkshopTotals
  care?: WorkshopCare | null
}

export interface CareChange extends WorkshopChange<object> {
  ref?: string
}

/** The cost of an entry that is created or edited. */
export interface CareCostEntry {
  action: 'create' | 'edit'
  target: WorkshopTarget
  at: string
  eventRef: string
  legacyEvent?: boolean
  setChanges: (changes: CareChange[] | null) => void
}

/** The bookings of entries that are about to be removed. */
export interface CareCostRemoval {
  action: 'delete'
  at: string
  /** Bookings of an entry that belongs to assembly work cannot stay without it. */
  removed: readonly { id: string; reverseOnly?: boolean }[]
  setChanges: (changes: CareChange[] | null) => void
}

export type CareCostContext = CareCostEntry | CareCostRemoval

export interface CareRotationContext {
  /** Id of the notice target being followed, a rotation group id when it is a rotation. */
  focusId?: string
  /** Opens a care editor, e.g. a reading of a chain for the measure action of the rotation. */
  edit: (editor: CareEditor) => void
}

interface CareWorkContext {
  event: ServiceEvent
  mode: 'correct' | 'cancel'
  onClose: () => void
}

export interface MaintenanceProps {
  rows: readonly CareRow[]
  zone: string
  now: string
  notices?: NoticePage | null
  events?: readonly ServiceEvent[] | null
  points?: readonly ServicePoint[] | null
  filter?: NoticeFilter
  onFilterChange?: (filter: NoticeFilter) => void
  onLoadMore?: (section: CareSection) => void
  hasMore?: Partial<Record<CareSection, boolean>>
  tab?: CareView
  onTabChange?: (tab: CareView) => void
  /** Adds the rotation tab; rendered only while that tab is open. */
  rotation?: (context: CareRotationContext) => ReactNode
  /** Says that the open list loads or failed to load. */
  listStatus?: ReactNode
  /** While true the tasks and counts of the previous filter stay in place. */
  loading?: boolean
  focusId?: string
  onTargetSelect?: (target: WorkshopTarget) => void
  onRotationNotice?: (notice: Notice) => void
  onReview: (changes: CareChange[], onCommitted: () => void) => void
  renderCostFields?: (context: CareCostContext) => ReactNode
  /** Corrects or cancels the assembly work, such as a refill, that a log entry belongs to. */
  renderWorkCorrection?: (context: CareWorkContext) => ReactNode
}

export type CareEditor =
  /** `clarify` opens an existing task to settle its start and earlier usage. */
  | { kind: 'task'; target?: WorkshopTarget; task?: ServiceTask; clarify?: boolean }
  | {
      kind: 'event'
      target?: WorkshopTarget
      taskId?: string
      event?: ServiceEvent
      /** Starts a new entry at this past instant instead of now. */
      presetTime?: ChangeTimeContext['original']
    }
  | { kind: 'series'; target?: WorkshopTarget; series?: ServiceSeries }
  | { kind: 'point'; target?: WorkshopTarget; seriesId?: string; preset?: SeriesDefinition; point?: ServicePoint }
  | { kind: 'deleteTask'; target: WorkshopTarget; task: ServiceTask }
  | { kind: 'deleteEvent'; target: WorkshopTarget; event: ServiceEvent }
  | { kind: 'deleteSeries'; target: WorkshopTarget; series: ServiceSeries }
  | { kind: 'deletePoint'; target: WorkshopTarget; point: ServicePoint }
