import type {
  ServiceEvent,
  ServicePayload,
  ServicePoint,
  ServiceSeries,
  ServiceTask,
  WorkshopOperation,
} from '@/api/workshop'
import { recordedTime, type AnchorDrift } from '../activityAnchors'
import { keptTime } from '../changeTimeValue'
import { assemblyServiceRemains, cancelHistory, correctHistory, historyEditability } from '../history/historyModel'
import { editDataOf, editTargetOf } from '../operationEdit'
import { cancelCare, careService, deletableEvent, eventLegacy } from './commands'
import type { CareChange } from './types'

/** Tasks and measurement series that are about to be removed. */
export interface RemovedCare {
  tasks: readonly Pick<ServiceTask, 'id' | 'name'>[]
  series: readonly Pick<ServiceSeries, 'id' | 'name' | 'unit'>[]
}

/** Everything recorded where the removed tasks and series were kept, whatever period or tab a page shows. */
export interface CareRecords {
  events: readonly ServiceEvent[]
  points: readonly ServicePoint[]
  operations: readonly WorkshopOperation[]
  /** The entries whose activity has been moved since. */
  drifts: readonly AnchorDrift[]
}

export interface CareDependents {
  events: readonly ServiceEvent[]
  points: readonly ServicePoint[]
}

export type DependentChoice = 'keep' | 'cancel'

/** The work that completed a removed task and the readings of a removed series. */
export function careDependents({ tasks, series }: RemovedCare, { events, points }: CareRecords): CareDependents {
  const taskIds = new Set(tasks.map(task => task.id))
  const seriesIds = new Set(series.map(item => item.id))
  return {
    events: events.filter(event => event.taskIds?.some(id => taskIds.has(id))),
    points: points.filter(point => seriesIds.has(point.seriesId)),
  }
}

/** What logged work records without the removed tasks. Their names stand in where nothing else describes it. */
function detached(work: Pick<ServiceEvent, 'taskIds' | 'description' | 'notes' | 'distanceM'>, { tasks }: RemovedCare) {
  const completed = tasks.filter(task => work.taskIds?.includes(task.id))
  return {
    taskIds: work.taskIds?.filter(id => !completed.some(task => task.id === id)),
    description: work.description || completed.map(task => task.name).join(', '),
    notes: work.notes,
    distanceM: work.distanceM,
  }
}

/** The recorded data of an operation without the removed tasks it completed. */
export function withoutTasks(data: WorkshopOperation['data'], removed: RemovedCare): WorkshopOperation['data'] {
  if (!removed.tasks.length) return data
  const service = data?.service as ServicePayload | undefined
  const actions = data?.actions?.map(action => ({ ...action, taskIds: detached(action, removed).taskIds }))
  return {
    ...data,
    ...(actions && { actions }),
    ...(service?.event && { service: { ...service, event: detached(service.event, removed) } }),
  }
}

interface Settlement {
  removed: RemovedCare
  dependents: CareDependents
  records: CareRecords
  choice: DependentChoice
  at: string
  /** Describes a reading in the log. */
  readingText: (series: RemovedCare['series'][number], value: number) => string
}

/** A reading cannot exist without its series. Keep its value as a log entry if requested. */
function settleReadings({ removed, dependents, records, choice, at, readingText }: Settlement) {
  const { operations, drifts } = records
  const changes: CareChange[] = []
  for (const point of dependents.points) {
    const operation = operations.find(item => item.id === point.operationId)
    const target = operation ? editTargetOf(operation) : point.target
    const cancellation = cancelCare(target, at, point.operationId)
    if (cancellation) changes.push(cancellation)
    const series = removed.series.find(item => item.id === point.seriesId)
    if (choice === 'cancel' || !series) continue
    changes.push(
      careService(target, keptTime(recordedTime(point, operations, drifts)), {
        event: { taskIds: [], description: readingText(series, point.value) },
      }),
    )
  }
  return changes
}

function fixedEvent(event: ServiceEvent, operation?: WorkshopOperation) {
  if (!operation) return !!event.operationId
  return historyEditability(operation) === 'recorded'
}

/** Keep work that did more than the removed tasks, such as a refill or work for several tasks. */
export function settleDependents(settlement: Settlement) {
  const { removed, dependents, records, choice, at } = settlement
  const { operations, drifts } = records
  const changes: CareChange[] = []
  /** Entries that no longer exist afterwards, so that their bookings need a decision. */
  const removedWork: ServiceEvent[] = []
  /** Entries that stay although the others are cancelled. */
  const kept: ServiceEvent[] = []
  /** Entries that cannot be changed from here. */
  const fixed: ServiceEvent[] = []
  const taskIds = new Set(removed.tasks.map(task => task.id))
  const assemblies = new Set<string>()

  for (const event of dependents.events) {
    const operation = operations.find(item => item.id === event.operationId)
    const own = deletableEvent(event)
    if (fixedEvent(event, operation)) {
      fixed.push(event)
      continue
    }
    if (choice === 'cancel') {
      if (own && event.taskIds?.every(id => taskIds.has(id))) {
        const change = operation
          ? cancelHistory(operation, at, [event])
          : cancelCare(event.target, at, event.operationId, eventLegacy(event))
        if (change) changes.push(change)
        removedWork.push(event)
        continue
      }
      kept.push(event)
    }
    if (operation) {
      const data = withoutTasks(editDataOf(operation), removed)
      if (!own) {
        if (!assemblyServiceRemains(event.target.id, data)) removedWork.push(event)
        if (assemblies.has(operation.id)) continue
        assemblies.add(operation.id)
      }
      const time = keptTime(recordedTime({ at: operation.at, operationId: operation.id }, operations, drifts))
      changes.push(correctHistory(operation, time, data))
    } else {
      const service = { event: detached(event, removed), legacy: eventLegacy(event) }
      changes.push(careService(event.target, { ok: true, at: event.at }, service))
    }
  }
  changes.push(...settleReadings(settlement))
  return { changes, removedWork, kept, fixed }
}
