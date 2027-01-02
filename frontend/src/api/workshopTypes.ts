import type { GearDefaultSportPredicate } from '@/api/types'
import type { PersonalCatalog } from '@/lib/gearSchema'
import type {
  Attribute,
  OptionSet,
  PartDefaults,
  UnitGroup,
  WorkshopSlot,
  WorkshopTemplate,
} from '@/lib/generatedGearSchema'
import type { CounterMetric, ReadingMetric, IntervalMetric, RotationMetric } from '@/lib/gearUsageMetrics'

export type WorkshopMetric = ReadingMetric

export interface WorkshopTarget {
  kind: string
  id: string
}

type WorkshopViewName = 'inventory' | 'equipment' | 'part' | 'compare' | 'history' | 'costs'

type WorkshopSection =
  | CareSection
  | 'items'
  | 'audit'
  | 'intervals'
  | 'operations'
  | 'evidence'
  | 'conflicts'
  | 'legacyConflicts'
  | 'proposals'

/** "presumed" lists the parts whose records name the equipment without proving that they are mounted. */
export type WorkshopMount = 'all' | 'current' | 'period' | 'former' | 'asOf' | 'presumed'

export type WorkshopStatus = 'active' | 'new' | 'stored' | 'retired' | 'mounted' | 'consumed' | 'unknown'

/** Status filters of the item list; "available" selects free parts, "retired" includes consumed ones. */
export type WorkshopStatusFilter = WorkshopStatus | 'available'

/** What a page shows; a list adds the section it reads. */
export interface WorkshopFilters {
  detail?: true
  /** Restricts items to equipment or parts; applied before paging. */
  kind?: 'gear' | 'part'
  /** Restricts items to parts whose type has this root type ("other" for unknown types); applied before paging. */
  typeGroup?: string
  maintenance?: NoticeFilter | 'withoutInterval'
  category?: string
  view?: WorkshopViewName
  gear?: string
  part?: string
  from?: string
  through?: string
  asOf?: string
  activity?: string
  secondFrom?: string
  secondThrough?: string
  mount?: WorkshopMount
  position?: string
  status?: WorkshopStatusFilter
  search?: string
  interval?: string
}

/** Only operations and evidence have an order, "desc" lists the newest first; the server refuses it for other sections. */
export type WorkshopQuery = WorkshopFilters & {
  /** At most WORKSHOP_PAGE_LIMIT; the server returns 50 without it. Each list sets its own, so filters carry none. */
  limit?: number
} & (
    | { section?: Exclude<WorkshopSection, 'operations' | 'evidence'>; order?: never }
    | { section: 'operations' | 'evidence'; order?: 'asc' | 'desc' }
  )

interface WorkshopRange {
  start?: string
  end?: string
}

export interface WorkshopLocation {
  state: WorkshopStatus
  source?: string
  gearId?: string
  parentId?: string
  gearState?: WorkshopStatus
  /** Equipment the records name for a part whose place is unknown; a hint, not a mount. */
  presumedGearId?: string
  free: boolean
  active: boolean
  reminders: boolean
  position?: string
  slot?: string
  bikePosition?: string
  positionReason?: string
  /** Mounted without a position although the layout there offers one for the part. */
  needsPosition?: boolean
  since?: string
  directSince?: string
}

interface WorkshopCounterEvidence {
  value: number
  minimum: number
  missing: number
  conflicts: number
  provisional: boolean
}

export interface WorkshopOpening {
  target: WorkshopTarget
  at: string
  value: number
  source: string
  estimated: boolean
}

/** How a counted value is to be read: an estimate also has a smaller proven minimum. */
export interface MetricCertainty {
  certainty: 'exact' | 'estimate' | 'minimum'
  /** Usage of some time is unknown. */
  historyGap: boolean
  /** Known uses that lack only this value. */
  missingReadings: number
}

export interface WorkshopCounter extends MetricCertainty {
  value: number
  minimum: number
  unattributed: number
  source: 'activities' | 'opening' | 'confirmation'
  complete: boolean
  conflict: boolean
  estimated: boolean
  provisional: boolean
  opening?: WorkshopOpening
  confirmed?: number
  before: WorkshopCounterEvidence
  after: WorkshopCounterEvidence
}

export type WorkshopTotals = Partial<Record<WorkshopMetric, WorkshopCounter>>

export interface WorkshopSpan {
  partId: string
  gearId: string
  position?: string
  start: string
  end?: string
}

export interface WorkshopRow {
  /** Additional standard mounting positions offered by this holder at the selected instant. */
  bikeSlots?: WorkshopSlot[]
  storedAttachments?: (WorkshopDirectSpan & { carrier: string; end: string })[]
  /** The earliest photo document of the equipment or part, for a thumbnail. */
  photoDocumentId?: string
  classification?: 'componentOnly' | 'ambiguous' | 'unknown' | ''
  /** How a part was bought; it says nothing about where the part is today. */
  condition?: 'new' | 'used'
  care?: WorkshopCare
  notices?: NoticePage
  identity?: WorkshopIdentity
  definition?: WorkshopIdentity['definition']
  target: WorkshopTarget
  number?: number
  name: string
  typeKey: string
  scope?: string
  review: string
  brand?: string
  model?: string
  attributes?: Record<string, unknown>
  /** Web pages about the item, from its identity. */
  links?: WorkshopLink[]
  today: WorkshopLocation
  at: WorkshopLocation
  group?: WorkshopSpan
  /** The local date a part's age counts from: its purchase, else its first mount. */
  age?: WorkshopAge
  /** The current fill of a fill part, such as sealant. */
  fill?: WorkshopFill
  totals: WorkshopTotals
  lifetime: WorkshopTotals
  sinceMount?: WorkshopTotals
  sinceDirect?: WorkshopTotals
  secondTotals?: WorkshopTotals
}

export interface WorkshopFill {
  /** Absent for a fill taken over from records without an initial fill. */
  initialMl?: number
  refilledMl: number
  lastRefill?: WorkshopAssemblyAction & { at: string; volumeMl?: number }
  /** YYYY-MM-DD in the workshop zone: the start of the current fill; a renewal starts a new one. */
  since?: string
  /** Refills since the current fill started. */
  refillCount?: number
}

export interface WorkshopAge {
  /** YYYY-MM-DD in the workshop zone. */
  since: string
  basis: 'purchase' | 'firstMount' | (string & {})
}

/** A recorded attachment: a part at equipment or in an assembly. */
export interface WorkshopDirectSpan {
  partId: string
  gearId?: string
  parentId?: string
  slot?: string
  bikePosition?: string
  positionReason?: string
  start: string
  end?: string
}

export interface WorkshopInterval extends WorkshopSpan {
  /** The recorded attachment behind the start of the mounting; older servers omit it. */
  recorded?: WorkshopDirectSpan
  /** Set when the position is documented only from this instant; before it the part was on the same gear. */
  positionFrom?: string
  previousPosition?: string
  visible: WorkshopRange
  continuesBefore: boolean
  continuesAfter: boolean
  atAsOf: boolean
  totals: WorkshopTotals
}

export interface WorkshopActivityRef {
  activityId: string
  startedAt: string
}

/** What one operation changed at one place; both parts are set for a replacement. */
export interface WorkshopExchange {
  slotLabels?: WorkshopSlot['labels']
  gearId?: string
  parentId?: string
  slot?: string
  position?: string
  removedPartId?: string
  mountedPartId?: string
  /** Moves of temporary occupants already represented by this replacement. */
  intermediateOperationIds?: string[]
  /** Start and usage of the mounting that ended. */
  removedSince?: string
  removedSinceUnknown?: boolean
  removedTotals?: WorkshopTotals
  /** The device's own reading at the change. */
  gearTotals?: WorkshopTotals
  /** The device's activities around the change. */
  before?: WorkshopActivityRef
  after?: WorkshopActivityRef
}

export interface WorkshopEvidence {
  target: WorkshopTarget
  gearId: string
  position?: string
  activityId: string
  /** The activity's display title; absent when it has none. */
  activityTitle?: string
  firstActivityId?: string
  sessionId: string
  startedAt: string
  endedAt?: string
  suppressed: boolean
  provisional: boolean
  readings: Partial<Record<WorkshopMetric, { value: number; source: string }>>
  coveredByOpening?: WorkshopMetric[]
  overrides?: { assignmentId: string; roleKey: string; distanceM?: number; movingTimeS?: number }[]
}

/** Why a proposed assignment was not made on its own. */
type WorkshopProposalReason = 'ambiguous' | 'timeChanged' | 'statusUnknown' | 'inactive' | 'unconfirmed'

export interface WorkshopProposal {
  activityId: string
  gearId: string
  /** Role the equipment gets when the proposal is confirmed. */
  role: string
  title: string
  source: string
  proposedStart: string
  startedAt: string
  state: WorkshopStatus
  reason: WorkshopProposalReason
  /** What confirming adds to the equipment. */
  usage: Partial<Record<WorkshopMetric, number>> | null
  /** Mounted parts that count the same activity. */
  parts: number
}

interface WorkshopAssignmentConflict {
  gearId: string
  activityId: string
  startedAt: string
  state: WorkshopStatus
}

export interface WorkshopLegacyConflict {
  target: WorkshopTarget
  record: { kind: string; id: string }
  code: string
  source: string
  metric?: CounterMetric
  /** What the point is about. */
  subject: 'mount' | 'status' | 'balance' | 'cost' | 'rotation' | 'service' | 'other' | (string & {})
  /** The step that settles it; `open` only leads to the gear or part. */
  action: 'mount' | 'status' | 'opening' | 'booking' | 'positions' | 'service' | 'rotation' | 'open' | (string & {})
  /** The rotation a point is about, as the older records describe it. */
  rotation?: {
    id: string
    name?: string
    memberIds: string[]
    interval?: RotationInterval
    /** The member the point is about, if it is about one. */
    partId?: string
  }
}

/** Why a restore from a backup left records of the backup out; the account kept its own history. */
type WorkshopRestoreReason = 'history_differs' | 'legacy_into_history' | 'own_equipment' | 'incomplete_archive'

/** A review point about a restore that kept the account's history; open until the user dismisses it. */
export interface WorkshopRestoreNotice {
  id: string
  reason: WorkshopRestoreReason | (string & {})
  exportedAt?: string
  recordedAt: string
  details?: {
    /** Backup records left out, per kind of record. */
    skipped?: Record<string, number>
    /** Records that failed while the backup's history was restored. */
    failed?: number
    /** Technical cause of an incomplete restore, in English. */
    error?: string
  }
}

export interface WorkshopView {
  audit?: WorkshopOperation[] | null
  /** Open notices of restores that kept the account's history; older servers omit them. */
  restoreNotices?: WorkshopRestoreNotice[]
  costs?: WorkshopCostView
  rotations?: RotationView[]
  notices?: NoticePage
  events?: ServiceEvent[] | null
  points?: ServicePoint[] | null
  redirectedFrom?: string
  revision: string
  zone: string
  activated: boolean
  takenOverAt?: string
  /** State of the automatic switch to the dated history; older servers omit it. */
  takeover?: WorkshopTakeoverState
  now: string
  asOf: string
  range: WorkshopRange
  secondRange?: WorkshopRange
  view: WorkshopViewName
  section: WorkshopSection
  mount: WorkshopMount
  gear?: WorkshopRow
  part?: WorkshopRow
  items: WorkshopRow[]
  positions: string[]
  /** Part groups of the items matching every other filter, including the status. */
  typeGroups?: string[]
  /** Items per status filter for every other filter; "all" counts the list without a status filter. */
  statusCounts?: Partial<Record<WorkshopStatusFilter | 'all', number>>
  intervals: WorkshopInterval[]
  operations: WorkshopOperation[]
  /** By operation: the parts that left and came at each place. */
  exchanges?: Record<string, WorkshopExchange[]>
  /** By corrected operation: the request that recorded its first version. */
  batches?: Record<string, string>
  /** By edit among `operations` and `audit`: the master data it replaced. */
  priorIdentities?: Record<string, WorkshopIdentity>
  /** By cancellation in `audit`: the entry it took back. */
  cancelled?: Record<string, WorkshopOperation>
  /** The receipts the cost entries among `operations` and `audit` refer to, named and marked when deleted. */
  receipts?: CostReceipt[]
  /** The measurement series the readings among `operations` and `audit` belong to, by series id. */
  measurementSeries?: Record<string, SeriesDefinition>
  /** Titles of the activities that operations anchor to or review and of first counted activities, by id. */
  activityTitles?: Record<string, string>
  intervalTotals?: WorkshopTotals
  evidence: WorkshopEvidence[]
  proposals: WorkshopProposal[] | null
  conflicts: WorkshopAssignmentConflict[]
  legacyConflicts: WorkshopLegacyConflict[]
  anchorIssues?: WorkshopIssue[]
  /** `reviews` counts, among the items, the entries that wait for a decision. */
  counts: Record<WorkshopSection, number> & { reviews?: number }
  nextCursor?: string
}

export type WorkshopRef =
  | { kind: 'account'; id?: string; localRef?: never }
  | { kind: string; id: string; localRef?: never }
  | { kind: string; id?: never; localRef: string }

/** One change of a batch. Its place in the batch is its order; `createWorkshopRequest` numbers it. */
export interface WorkshopChange<Data extends object = Record<string, unknown>> {
  kind: string
  at: string
  ref?: string
  target: WorkshopRef
  data: Data
  supersedes?: string
  beforeId?: string
}

export interface WorkshopRequest {
  requestId: string
  revision: string
  changes: readonly (WorkshopChange<object> & { order: number })[]
  decisions?: Record<string, string>
}

export interface WorkshopCommitRequest extends WorkshopRequest {
  digest: string
}

export interface WorkshopMove {
  crankStorage?: boolean
  crankExchange?: string
  partId: string
  remoteFunctions?: string[]
  gearId?: string
  parentId?: string
  slot?: string
  bikePosition?: string
  positionReason?: string
  correctSide?: boolean
  positions?: Record<string, string>
}

export interface WorkshopIdentityInput {
  name: string
  typeKey: string
  condition?: string
  scope?: string
  templateKey?: string
  presetGearTypeKey?: string
  subType?: string
  brand?: string
  model?: string
  purchasedAt?: string
  notes?: string
  serialNumber?: string
  weightG?: number
  applicableSportPredicates?: GearDefaultSportPredicate[]
  modifiers?: Record<string, unknown>
  attributes?: Record<string, unknown>
  freeFields?: { key: string; label: string; value: unknown; unitGroup?: string; unit?: string }[]
  preferredUnits?: Record<string, string>
  approveProposal?: boolean
  /** Web pages about the item, such as where it was bought; http and https only. */
  links?: WorkshopLink[]
}

export interface WorkshopLink {
  url: string
  label?: string
}

export interface WorkshopIdentity extends WorkshopIdentityInput {
  definition: {
    role?: string
    presetGearTypeKey?: string
    target: WorkshopTarget
    typeKey: string
    typePath?: string[]
    scope?: string
    defaults?: PartDefaults
    template?: WorkshopTemplate
    options?: Record<string, string>
    numbers?: Record<string, number>
  }
  labelDe?: string
  labels?: Record<string, string>
  fields?: Record<string, Attribute>
  optionSets?: Record<string, OptionSet>
  unitGroups?: Record<string, UnitGroup>
}

export interface WorkshopAssemblyAction {
  kind: 'initialFill' | 'refill' | 'keepFill' | 'renewFill' | 'discardFill' | 'partialReplacement' | 'repair'
  partId: string
  parentId: string
  replacementPartId?: string
  confirmedClosed?: boolean
  volume?: number
  unit?: string
  purchaseGearId?: string
  fundingPostingId?: string
  postingIds?: string[]
  taskIds?: string[]
  count?: number
  confirmedUnknownSize?: boolean
  side?: string
  position?: string
  note?: string
}

export interface WorkshopEffects extends Record<string, unknown> {
  identity?: WorkshopIdentity
  actions?: WorkshopAssemblyAction[]
  moves?: WorkshopMove[]
  review?: { activityId: string; decision: string }
  anchor?: { activityId: string; boundary: 'start' | 'end' }
  state?: string
  zone?: string
  reason?: string
  since?: string
  balances?: Partial<Record<CounterMetric, number>>
  estimated?: boolean
  catalog?: PersonalCatalog
  legacy?: Record<string, unknown>
}

export interface WorkshopOperation {
  id: string
  requestId: string
  sequence: number
  at: string
  order: number
  /** One-based position among simultaneous entries before filtering and paging. */
  displayOrder?: number
  kind: string
  version: number
  source: string
  target: WorkshopTarget
  data: WorkshopEffects | null
  /** Current target of an edit after a merge. The recorded target remains in the journal. */
  editTarget?: WorkshopTarget
  /** Complete effective effects for editing, including any combined service tasks or posting. */
  editData?: WorkshopOperation['data']
  /** Metrics for which this share contributes to the selected opening balance. */
  activeShareMetrics?: string[]
  /** Recorded identity of the source of a merged entry. */
  origin?: { name: string; number?: number }
  /** Journal evidence for a shared entry that is editable elsewhere. */
  evidenceOnly?: boolean
  supersedes?: string
  beforeId?: string
  /** The entry is permanent; the server accepts neither a correction nor a cancellation. */
  final?: boolean
}

export interface WorkshopIssue {
  key: string
  code: string
  target: WorkshopTarget
  severity: string
  /** `change` for an issue the previewed change raises; `existing` for one the account already had (listed under review). */
  scope?: 'change' | 'existing'
  parameters?: Record<string, unknown>
  choices?: string[]
}

export interface WorkshopImpact {
  target: WorkshopTarget
  activities: string[] | null
  before: WorkshopTotals
  after: WorkshopTotals
}

export interface WorkshopLegacyTotals {
  gear: number
  parts: number
  assignments: number
  activityAssignments: number
  swaps: number
  rotations: number
  members: number
  costs: number
  unknownCurrency: number
  amounts: Record<string, number> | null
  gearUsage: Partial<Record<WorkshopMetric, number>> | null
  partUsage: Partial<Record<WorkshopMetric, number>> | null
}

/**
 * Why an account still uses its legacy equipment data, or what the automatic
 * switch reconciled. `checking` needs nothing from the user.
 */
type WorkshopTakeoverStateName =
  'activated' | 'checking' | 'unbalanced' | 'blocked' | 'retrying' | 'failed' | 'disabled'

export interface WorkshopTakeoverState {
  state: WorkshopTakeoverStateName
  /** For `unbalanced`: balance_loss, invalid_identity, unresolved_assignment, cost_overflow or source_totals; for `failed`: permanent or exhausted. */
  reason?: string
  metric?: WorkshopMetric
  /** For `blocked`: the codes of the blocking issues. */
  codes?: string[]
  /** The gear or parts behind `reason` or `codes`, as far as one entry causes them (at most 20). */
  items?: WorkshopTakeoverItem[]
  checkedAt?: string
  nextAttemptAt?: string
  attempts?: number
  zone?: string
  zoneSource?: 'activities' | 'profile' | 'default'
  /** Stored totals of an automatic switch; a switch started by hand has none. */
  reconciliation?: {
    at: string
    before: WorkshopLegacyTotals
    after: WorkshopLegacyTotals
    conflicts: number
    /** Legacy amounts the switch completed from other evidence of the account. */
    costs?: WorkshopTakeoverCosts | null
    /** Legacy entries that received the only layout of their type. */
    templates?: number
    /** Causes of the changed usage totals; per scope and metric the deltas add up to after minus before. */
    explanations?: WorkshopTakeoverExplanation[]
    /** Fills taken over; `inAssembly` stayed in their part. Their initial volume is unknown. */
    fills?: { count: number; inAssembly: number }
    /** Parts in an inferred layout: positions given by type or recorded side, and those left for review then. */
    positions?: { placed: number; open: number }
  }
}

export interface WorkshopTakeoverExplanation {
  scope: 'gear' | 'part'
  metric: WorkshopMetric
  code:
    | 'rotation_double_count_removed'
    | 'multisport_double_count_removed'
    | 'recorded_usage_added'
    | 'invalid_total_removed'
    | 'time_recounted'
  delta: number
  /** Number of gear or parts behind the delta. */
  count: number
}

/** A gear or part that keeps the automatic switch waiting, with its cause. */
export interface WorkshopTakeoverItem {
  target: WorkshopTarget
  code: string
  metric?: WorkshopMetric
  name?: string
  /** For a part: the gear it is recorded at today. */
  gearId?: string
  gearName?: string
}

/**
 * Amounts given the only currency the account ever used, part purchases and
 * services paid by the only gear their part was recorded at, part purchases
 * booked as stock.
 */
interface WorkshopTakeoverCosts {
  currency?: string
  currencyAmounts?: number
  gearPayers?: number
  stockPayers?: number
}

export interface WorkshopMountUse extends WorkshopSpan {
  /** Set where the position is documented only from that instant. */
  positionFrom?: string
  previousPosition?: string
  activities?: number
  distanceM?: number
  movingTimeS?: number
  /** The same readings with what is known about them. */
  totals?: WorkshopTotals
}

interface WorkshopMounts {
  direct: WorkshopDirectSpan[] | null
  /** Mountings at gear with what the activities prove for them. */
  effective: WorkshopMountUse[] | null
}

export interface WorkshopPreview {
  mountImpact?: { before: WorkshopMounts; after: WorkshopMounts }
  costImpact?: CostImpact[]
  references?: Record<string, WorkshopTarget>
  serviceImpact?: ServiceImpact[] | null
  revision: string
  digest: string
  operations: WorkshopOperation[] | null
  impact: WorkshopImpact[] | null
  issues: WorkshopIssue[] | null
  /** Both records and the outcome when the change merges them. */
  merge?: MergeSummary
  /** Names of the receipts the operations and cost impact refer to, by id. */
  receiptTitles?: Record<string, string>
  /** What the preview mentions, by id: equipment and parts, also those it creates, recorded tasks and series. */
  names?: Record<string, { name: string; number?: number }>
  /** Titles of the activities the preview mentions, by id; untitled activities are left out. */
  activityTitles?: Record<string, string>
  /** The recorded operations that `operations` correct or cancel, by id. */
  superseded?: Record<string, WorkshopOperation>
}

export interface WorkshopResult {
  references?: Record<string, WorkshopTarget>
  requestId: string
  revision: string
  operationIds: string[]
}

/** A record taken over from the older data. Kind is its source table. */
export interface LegacyReference {
  kind: string
  id: string
}

export type CareMetric = IntervalMetric

export type DueState = 'current' | 'dueSoon' | 'due' | 'overdue' | 'unclear' | 'completed'

export type WearDirection = 'increasing' | 'decreasing'

export type NoticeFilter = 'open' | 'due' | 'dueSoon' | 'measurement' | 'unclear' | 'all'

export type CareSection = 'notices' | 'events' | 'points'

export interface MaintenanceCondition {
  metric: CareMetric
  limit: number
  lead?: number
}

export interface TaskDefinition {
  /** Keeps the start of an imported interval open when it is corrected. */
  unknownStart?: boolean
  key?: string
  name: string
  start: string
  /** Somebody named the start; otherwise the calendar days of a part count from its first mounting. */
  startStated?: boolean
  zone: string
  oneOff?: boolean
  date?: string
  leadDays?: number
  warningPercent?: number
  conditions?: MaintenanceCondition[]
}

export interface ServiceTask extends TaskDefinition {
  id: string
  target: WorkshopTarget
  operationId?: string
  invalidDefinition?: boolean
  importedCompletion?: boolean
}

export interface ConditionStatus extends MaintenanceCondition, MetricCertainty {
  state: DueState
  value: number
  minimum: number
  remaining: number
  complete: boolean
  conflict?: boolean
  provisional?: boolean
  source: string
  unreachableWarning?: boolean
  /** Where calendar days begin to count. */
  since?: string
  dueAt?: string
  /** Usage by earlier records, set while an unproven counter hides their more urgent reminder. */
  reported?: { value: number; state: 'dueSoon' | 'due' | 'overdue' }
}

export interface TaskStatus {
  id: string
  target: WorkshopTarget
  oneOff: boolean
  since: string
  lastServiceId?: string
  state: DueState
  /** The most urgent reminder of earlier records that is neither proven nor settled. */
  reported?: 'dueSoon' | 'due' | 'overdue'
  primary: number
  conditions?: ConditionStatus[]
  dueAt?: string
}

export interface SeriesDefinition {
  name: string
  key: string
  unit: string
  direction: WearDirection
  limit?: number
}

export interface MeasurementSeries extends Omit<SeriesDefinition, 'name'> {
  id: string
  target: WorkshopTarget
}

export interface ServiceSeries extends MeasurementSeries {
  operationId: string
  name: string
}

export interface MeasurementPoint {
  id: string
  seriesId: string
  at: string
  order: number
  value: number
}

export interface ServicePoint extends MeasurementPoint {
  operationId: string
  target: WorkshopTarget
}

export interface MeasurementStatus extends MeasurementSeries {
  latest?: MeasurementPoint
  warning: boolean
}

interface ServiceWork {
  taskIds?: string[]
  description?: string
  notes?: string
  /** The reading an entry states for the part, in metres; the form keeps it. */
  distanceM?: number
}

export interface ServiceEvent extends ServiceWork {
  id: string
  /** The work on an assembly, such as a refill, that settled the tasks. */
  work?: string
  operationId?: string
  legacy?: boolean
  target: WorkshopTarget
  at: string
  order: number
}

/**
 * Local days in which an estimated usage limit is likely reached if usage
 * stays as it was; both ends are the first instants of their days, inclusive.
 */
export interface DueWindow {
  from: string
  through: string
}

export interface TaskForecast {
  taskId: string
  asOf: string
  from: string
  throughExclusive: string
  active: boolean
  eligibleDays: number
  uses: number
  missingDays: number
  missingUses: number
  conditions?: { metric: CareMetric; dailyRate: number; dueAt?: string; dueWindow?: DueWindow }[]
  /** For an estimate, the first day of `dueWindow`; otherwise an exact deadline. */
  dueAt?: string
  /** The earliest estimated range; older servers name only `dueAt`. */
  dueWindow?: DueWindow
  estimated: boolean
}

interface ServiceView {
  tasks: TaskStatus[] | null
  measurements: MeasurementStatus[] | null
  forecasts: TaskForecast[] | null
}

export interface ServiceImpact {
  target: WorkshopTarget
  before: ServiceView
  after: ServiceView
}

export interface WorkshopCare extends ServiceView {
  definitions: ServiceTask[] | null
  series: ServiceSeries[] | null
}

export interface Notice {
  name?: string
  /** The default the task or measurement series was created from. */
  key?: string
  targetName?: string
  id: string
  kind: 'task' | 'measurement' | 'rotation'
  target: WorkshopTarget
  gearId?: string
  /** The slot on the equipment, which tells apart parts of one name. */
  position?: string
  /** Name of the equipment in `gearId`, so account-wide lists need no item rows. */
  gearName?: string
  /** Concerns stock or stored equipment; listed after everything in use. */
  stored?: boolean
  state: DueState | 'wearLimit'
  dueAt?: string
  estimated?: boolean
  /** The range of an estimated `dueAt`. */
  dueWindow?: DueWindow
  task?: TaskStatus
  measurement?: MeasurementStatus
  rotation?: {
    id: string
    target: WorkshopTarget
    metric: CareMetric
    limit: number
    minimum: number
    complete: boolean
  }
}

export interface NoticeCounts {
  open: number
  tasks: number
  measurements: number
  rotations: number
  parts: number
  unclear: number
  /** Every notice kind per list filter. `due` includes overdue notices and reached wear limits. */
  all: number
  due: number
  dueSoon: number
  current: number
  /** The share of `due` that concerns stock. */
  stored: number
}

export interface NoticePage {
  counts: NoticeCounts
  first?: Notice
  matches: number
  rows: Notice[] | null
}

export interface ServicePayload {
  task?: TaskDefinition
  event?: ServiceWork
  series?: SeriesDefinition
  point?: { seriesId: string; value: number }
  legacy?: LegacyReference
}

export type CostKind = 'purchase' | 'service' | 'document'

export type CostState = 'booked' | 'included' | 'unknownPrice' | 'ambiguous'

export interface CostPosting {
  id: string
  kind: CostKind
  state: CostState
  target?: WorkshopTarget
  payerGearId?: string
  storage?: boolean
  at?: string
  amount?: string
  currency?: string
  serviceId?: string
  fundingPostingId?: string
  chargeReceiptId?: string
  receiptIds?: string[]
  sourceIds?: string[]
}

export interface CostReceipt {
  id: string
  amount?: string
  currency?: string
  split?: boolean
  ambiguous?: boolean
  /** The receipt file was deleted, or was missing from a restored archive; its bookings keep their amounts. */
  deleted?: boolean
  /** The receipt's document title, else its file name; absent once the file is gone. */
  title?: string
}

export interface CurrencyCost {
  currency: string
  amount: string
  complete: boolean
  perKm: string | null
  perMovingHour: string | null
}

interface CostIssue {
  code: 'ambiguousPosting' | 'ambiguousReceipt' | 'unknownPrice' | 'unknownCurrency' | 'unknownDate' | 'unknownPayer'
  postingId?: string
  receiptId?: string
}

export interface CostReport {
  totals: CurrencyCost[] | null
  postings: CostPosting[] | null
  /** Charges without a date, which a bounded report cannot place in its period; never part of its totals. */
  undated?: CostPosting[] | null
  relatedPurchases: CostPosting[] | null
  issues: CostIssue[] | null
}

export interface ComparisonMetric extends MetricCertainty {
  value: number
  minimum: number
  complete: boolean
  estimated: boolean
  provisional: boolean
  conflict: boolean
}

type ComparisonUsage = Partial<Record<WorkshopMetric, ComparisonMetric>>

export interface PeriodComparison {
  period: { from: string; through: string }
  start: string
  end: string
  calendarDays: number
  usage: ComparisonUsage
  costs: CostReport
}

export interface LifetimeRow {
  partId: string
  typeId: string
  status: 'active' | 'stored' | 'retired' | 'consumed' | 'unknown'
  end?: string
  removalReason?: string
  completed: boolean
  complete: boolean
  mountedSeconds: number
  positions: WorkshopSpan[] | null
  usage: ComparisonUsage
  costs: CostReport
}

/** Covers the parts of the type and of the types derived from it. */
export interface LifetimeAverage {
  typeId: string
  count: number
  /** The parts behind the average. */
  partIds: string[]
  mountedSeconds: number
  usage: Partial<Record<WorkshopMetric, number>>
  /** How many of the lifetimes know a metric exactly and form its average. */
  usageCount: Partial<Record<WorkshopMetric, number>>
  costs: { currency: string; amount: string }[] | null
}

interface LifetimeComparison {
  rows: LifetimeRow[] | null
  averages: LifetimeAverage[] | null
}

export interface WorkshopCostView extends CostReport {
  receipts: CostReceipt[] | null
  operations: Record<string, string> | null
  receiptOperations: Record<string, string> | null
  /** Names of the equipment and parts the bookings refer to, by id. */
  names?: Record<string, string>
  /** Ids of the service entries among those of the bookings that were taken over; a change refers to them differently. */
  legacyServices?: string[] | null
  /** The activity boundary a booking was recorded at, by posting id; drifted once the activity has been moved. */
  anchors?: Record<string, { activityId: string; boundary: 'start' | 'end'; drifted?: boolean }>
  periods?: PeriodComparison[] | null
  lifetimes?: LifetimeComparison
}

export interface CostImpact {
  postingId: string
  before?: CostPosting
  after?: CostPosting
}

export interface RotationInterval {
  metric: RotationMetric
  limit: number
}

export interface RotationGroup {
  id: string
  gearId: string
  position: string
  name?: string
  legacy?: boolean
  createdAt?: string
  memberIds: readonly string[]
  order?: readonly string[]
  interval?: RotationInterval
}

interface RotationMeasurement {
  id: string
  target: WorkshopTarget
  key: string
  unit: string
  direction: 'increasing' | 'decreasing'
  limit?: number
  latest?: { id: string; seriesId: string; at: string; order: number; value: number }
  warning: boolean
}

export interface RotationUsage extends MetricCertainty {
  value: number
  minimum: number
  complete: boolean
  conflict: boolean
  estimated: boolean
  provisional: boolean
  source: string
}

interface RotationProgress extends RotationInterval {
  /** The due state of the mounted member, by the same rule as maintenance tasks. */
  state?: DueState
  minimum: number
  fraction: number
  complete: boolean
  due: boolean
  remaining?: number
  overrun?: number
  unclear: boolean
  /** The swap forecast; only the mounted member of a running rotation has one. */
  forecast?: TaskForecast
}

interface RotationCandidate {
  selectable: boolean
  reasons?: readonly string[]
  confirmations?: readonly string[]
  compatibility?: readonly { partId: string; parent?: WorkshopTarget; slot?: string; code: string; blocking: boolean }[]
}

export interface RotationMemberView {
  partId: string
  number?: number
  state: string
  availability: WorkshopLocation
  storageSince?: string
  installation?: WorkshopSpan
  startUnknown?: boolean
  installUsage?: Partial<Record<WorkshopMetric, RotationUsage>>
  lifetime: Partial<Record<WorkshopMetric, RotationUsage>>
  measurementKey?: string
  measurement?: RotationMeasurement
  progress?: RotationProgress
  candidate: RotationCandidate
}

export interface RotationView extends RotationGroup {
  rows: readonly RotationMemberView[]
  activePartId?: string
  occupantPartId?: string
  occupantGroupId?: string
  canEnrollOccupant: boolean
  lastMountedPartId?: string
  nextPartId?: string
  nextAction: 'mount' | 'replace'
  partType?: string
  noSuggestionReason?: string
  paused: boolean
}

/** What a merge can move to the remaining item. */
export type MergeReference =
  | 'activities'
  | 'documents'
  | 'parts'
  | 'maintenance'
  | 'measurements'
  | 'tasks'
  | 'costs'
  | 'setups'
  | 'rotations'
  | 'rules'

interface MergeUsage {
  totals: WorkshopTotals
  lastUsedAt?: string
}

export interface MergeRecord extends MergeUsage {
  target: WorkshopTarget
  number?: number
  name: string
  brand?: string
  model?: string
  typeKey: string
}

/** What a merge does, computed by the server: `source` goes into `primary`, which remains. */
export interface MergeSummary {
  source: MergeRecord
  primary: MergeRecord
  /** Usage of the remaining item; missing while the merge is blocked or waits for an answer. */
  result?: MergeUsage
  /** Activities recorded with both; each counts once in the result. */
  sharedActivities: number
  moved: Partial<Record<MergeReference, number>>
  /** The source stays as a retired alias; otherwise it is removed. */
  keepsAlias: boolean
}
