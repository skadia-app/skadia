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
import { correctHistory, historyEditability } from '../history/historyModel'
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

/**
 * Decides what happens to the entries that depend on removed tasks and series; the server refuses a removal that
 * leaves them behind. Kept work loses its reference to the task. A reading cannot exist without its series, so a
 * kept one becomes an entry of the log. Work that did more than the removed tasks, such as a refill or an entry for
 * several tasks, is kept either way.
 */
export function settleDependents({
  removed,
  dependents,
  records,
  choice,
  at,
  readingText,
}: {
  removed: RemovedCare
  dependents: CareDependents
  records: CareRecords
  choice: DependentChoice
  at: string
  /** Describes a reading in the log. */
  readingText: (series: RemovedCare['series'][number], value: number) => string
}) {
  const { operations, drifts } = records
  const changes: CareChange[] = []
  /** Entries that no longer exist afterwards, so that their bookings need a decision. */
  const removedWork: ServiceEvent[] = []
  /** Entries that stay although the others are cancelled. */
  const kept: ServiceEvent[] = []
  /** Entries that cannot be changed from here. */
  const fixed: ServiceEvent[] = []
  const taskIds = new Set(removed.tasks.map(task => task.id))
  const operationOf = (entry: { operationId?: string }) => operations.find(item => item.id === entry.operationId)
  const assemblies = new Set<string>()

  for (const event of dependents.events) {
    const operation = operationOf(event)
    const own = deletableEvent(event)
    if ((event.operationId && !operation) || (operation && historyEditability(operation) === 'recorded')) {
      fixed.push(event)
      continue
    }
    if (choice === 'cancel') {
      if (own && event.taskIds?.every(id => taskIds.has(id))) {
        const change = cancelCare(operation?.target ?? event.target, at, event.operationId, eventLegacy(event))
        if (change) changes.push(change)
        removedWork.push(event)
        continue
      }
      kept.push(event)
    }
    if (!own) {
      // The work identifies its entry, and a corrected work is a new one.
      removedWork.push(event)
      if (assemblies.has(event.operationId!)) continue
      assemblies.add(event.operationId!)
    }
    if (operation) {
      const time = keptTime(recordedTime({ at: operation.at, operationId: operation.id }, operations, drifts))
      changes.push(correctHistory(operation, time, withoutTasks(operation.data, removed)))
    } else {
      const service = { event: detached(event, removed), legacy: eventLegacy(event) }
      changes.push(careService(event.target, { ok: true, at: event.at }, service))
    }
  }
  for (const point of dependents.points) {
    const target = operationOf(point)?.target ?? point.target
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
  return { changes, removedWork, kept, fixed }
}
