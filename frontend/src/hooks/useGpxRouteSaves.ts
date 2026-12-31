import { useLayoutEffect, useMemo, useSyncExternalStore } from 'react'
import { ApiError } from '@/api/client'
import { createGpxRoute, type CreateGpxRouteRequest, type CreateGpxRouteResult } from '@/api/routes'
import { authSession } from '@/lib/authSession'
import { newUuid } from '@/lib/uuid'

/** The id belongs to this preview or draft only. It never leaves the tab. */
export type GpxSaveEntry = Pick<CreateGpxRouteRequest, 'route' | 'tag_ids'> & { id: number }

export type GpxSaveResult =
  | { kind: 'saved'; status: 201 | 200; route: CreateGpxRouteResult['route'] }
  /** Already created, but the local draft still needs a decision before binding. */
  | { kind: 'changed'; status: 201 | 200; route: CreateGpxRouteResult['route'] }
  | { kind: 'duplicate' }
  | { kind: 'uncertain' }
  | { kind: 'failed'; status: number; code?: string }

type Results = ReadonlyMap<number, GpxSaveResult>
type Snapshot = { pendingId: number | null; results: Results }
type Operation = { id: number; payload: string; operation_id: string; allow_copy: boolean }

function payloadOf({ route, tag_ids }: GpxSaveEntry) {
  return JSON.stringify({ route, tag_ids })
}

async function submit(operation: Operation, signal: AbortSignal, resolving: boolean): Promise<GpxSaveResult> {
  const { operation_id, allow_copy, payload } = operation
  try {
    const data: Pick<GpxSaveEntry, 'route' | 'tag_ids'> = JSON.parse(payload)
    const { status, route } = await createGpxRoute({ ...data, operation_id, allow_copy }, signal)
    if (status === 200 && route.version > 1) return { kind: 'changed', status, route }
    return { kind: 'saved', status, route }
  } catch (error) {
    // A lost or malformed success and an intermediary error can all follow a commit.
    if (!(error instanceof ApiError) || error.status < 400 || error.status >= 500 || error.status === 408) {
      return { kind: 'uncertain' }
    }
    const code = error.json?.code
    if (error.status === 409 && code === 'duplicate') return { kind: 'duplicate' }
    // A replay refused before reaching the handler tells us nothing about the first attempt.
    if (resolving && ![400, 409, 413].includes(error.status)) return { kind: 'uncertain' }
    return { kind: 'failed', status: error.status, code: typeof code === 'string' ? code : undefined }
  }
}

function createSaves(enabled: boolean) {
  const session = authSession.streams.signal
  const listeners = new Set<() => void>()
  const operations = new Map<number, Operation>()
  let snapshot: Snapshot = { pendingId: null, results: new Map() }
  let active = false
  let running: AbortController | null = null

  function publish(pendingId: number | null, results = snapshot.results) {
    snapshot = { pendingId, results }
    for (const listener of listeners) listener()
  }

  function close() {
    active = false
    running?.abort()
    running = null
    operations.clear()
    publish(null, new Map())
  }

  function hide(event: PageTransitionEvent) {
    if (!event.persisted) return close()
    active = false
    running?.abort()
    running = null
    // A cached draft survives. The interrupted request may already have committed.
    const { pendingId, results } = snapshot
    if (pendingId !== null) publish(null, new Map(results).set(pendingId, { kind: 'uncertain' }))
  }

  function show(event: PageTransitionEvent) {
    if (event.persisted && !session.aborted) active = true
  }

  function attach() {
    if (!enabled || session.aborted) return
    active = true
    session.addEventListener('abort', close, { once: true })
    window.addEventListener('pagehide', hide)
    window.addEventListener('pageshow', show)
    return () => {
      session.removeEventListener('abort', close)
      window.removeEventListener('pagehide', hide)
      window.removeEventListener('pageshow', show)
      close()
    }
  }

  function record(operation: Operation, response: GpxSaveResult, signal: AbortSignal) {
    const result: GpxSaveResult = signal.aborted ? { kind: 'uncertain' } : response
    const { id } = operation
    if (result.kind === 'saved' || result.kind === 'changed') operations.delete(id)
    publish(id, new Map(snapshot.results).set(id, result))
    return result
  }

  async function run(batch: Operation[]): Promise<Results> {
    const completed = new Map<number, GpxSaveResult>()
    if (!active || running || !batch.length) return completed
    const controller = new AbortController()
    running = controller
    try {
      for (const operation of batch) {
        const { id } = operation
        if (controller.signal.aborted) break
        operations.set(id, operation)
        publish(id)
        const response = await submit(operation, controller.signal, snapshot.results.get(id)?.kind === 'uncertain')
        if (running !== controller) return new Map()
        completed.set(id, record(operation, response, controller.signal))
      }
      return completed
    } finally {
      if (running === controller) {
        running = null
        publish(null)
      }
    }
  }

  // Snapshot the whole selection before the first await. Even the last row
  // must use the values that were confirmed when the batch started.
  function save(entries: readonly GpxSaveEntry[]) {
    const batch = new Map<number, Operation>()
    if (!active || running) return run([])
    for (const entry of entries) {
      const { id } = entry
      const previous = snapshot.results.get(id)
      if (batch.has(id) || previous?.kind === 'saved' || previous?.kind === 'changed' || previous?.kind === 'uncertain')
        continue
      const payload = payloadOf(entry)
      if (previous?.kind === 'duplicate' && operations.get(id)?.payload === payload) continue
      batch.set(id, { id, payload, operation_id: newUuid(), allow_copy: false })
    }
    return run([...batch.values()])
  }

  // A committed earlier revision is a decision for the current draft, not a binding.
  function reviewSaved(id: number, saved: Extract<GpxSaveResult, { kind: 'saved' }>) {
    const changed = { ...saved, kind: 'changed' as const }
    if (snapshot.results.get(id) === saved) publish(null, new Map(snapshot.results).set(id, changed))
    return changed
  }

  // An edited row needs a new check. Never lose an unresolved attempt.
  function revise(ids: Iterable<number>) {
    if (!active || running) return
    const results = new Map(snapshot.results)
    for (const id of ids) {
      const previous = results.get(id)
      if (previous?.kind !== 'duplicate' && previous?.kind !== 'failed' && previous?.kind !== 'changed') continue
      operations.delete(id)
      results.delete(id)
    }
    if (results.size !== snapshot.results.size) publish(null, results)
  }

  /** Retry never reads the current form, including when the lost request was a copy. */
  function retry(id: number) {
    const previous = snapshot.results.get(id)
    const operation = operations.get(id)
    return run(operation && (previous?.kind === 'uncertain' || previous?.kind === 'failed') ? [operation] : [])
  }

  function saveCopy(entry: GpxSaveEntry, reviewedDraft?: GpxSaveResult) {
    const { id } = entry
    const previous = snapshot.results.get(id)
    if (previous?.kind !== 'duplicate' && previous?.kind !== 'changed') return run([])
    const payload = payloadOf(entry)
    // A duplicate refers to the exact checked payload. A local draft can
    // diverge from a committed route, but only the current decision authorizes a copy.
    if (previous.kind === 'changed' ? previous !== reviewedDraft : operations.get(id)?.payload !== payload) {
      return run([])
    }
    return run([{ id, payload, operation_id: newUuid(), allow_copy: true }])
  }

  return {
    attach,
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    snapshot: () => snapshot,
    actions: { save, retry, saveCopy, reviewSaved, revise, cancel: () => running?.abort() },
  }
}

/**
 * Mount once per preview or planner edit, outside transient dialogs. Pass the
 * stable preview object or edit-session symbol, changing it on every new file.
 * Actions resolve to outcomes for this attempt only. An ignored action returns
 * an empty map. The owner decides when to bind an accepted route version.
 */
export function useGpxRouteSaves(scope: object | symbol | null) {
  const saves = useMemo(() => createSaves(scope !== null), [scope])
  useLayoutEffect(saves.attach, [saves])
  const state = useSyncExternalStore(saves.subscribe, saves.snapshot)
  return { ...state, ...saves.actions }
}
