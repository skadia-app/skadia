import type { PlannedRoute } from '@/api/routes'
import { authSession } from '@/lib/authSession'
import type { GpxSelection } from './selection'

export type GpxHandoffFailureReason = 'unavailable' | 'busy' | 'failed'

export interface PendingGpxHandoff {
  id: symbol
  sessionRevision: number
  userId: string
  draft: PlannedRoute
  selection: GpxSelection
  originPath: string
  targetPath: string
  reachedTarget: boolean
}

export interface GpxReturnSelection {
  id: symbol
  sessionRevision: number
  userId: string
  selection: GpxSelection
  reason: GpxHandoffFailureReason
  originPath: string
  targetPath: string
  reachedTarget: boolean
}

// Purely in-memory tab-scoped handoff. Never touches storage, URL, or browser history.
let pendingHandoff: PendingGpxHandoff | null = null
let returnSelection: GpxReturnSelection | null = null
let boundSignal: AbortSignal | null = null
let pagehideBound = false

function detachListeners() {
  if (boundSignal) {
    boundSignal.removeEventListener('abort', clearGpxHandoff)
    boundSignal = null
  }
  if (pagehideBound && typeof window !== 'undefined') {
    window.removeEventListener('pagehide', clearGpxHandoff)
    pagehideBound = false
  }
}

function attachListeners() {
  const signal = authSession.streams.signal
  if (signal.aborted) {
    clearGpxHandoff()
    return false
  }
  if (boundSignal !== signal) {
    if (boundSignal) boundSignal.removeEventListener('abort', clearGpxHandoff)
    signal.addEventListener('abort', clearGpxHandoff, { once: true })
    boundSignal = signal
  }
  if (!pagehideBound && typeof window !== 'undefined') {
    window.addEventListener('pagehide', clearGpxHandoff, { once: true })
    pagehideBound = true
  }
  return true
}

function detachIfEmpty() {
  if (!pendingHandoff && !returnSelection) detachListeners()
}

/** Drops every ephemeral GPX handoff and return selection in this tab. */
export function clearGpxHandoff(): void {
  pendingHandoff = null
  returnSelection = null
  detachListeners()
}

export function stageGpxPlannerHandoff({
  userId,
  draft,
  selection,
  originPath = '/routes',
  targetPath = '/map',
}: {
  userId: string
  draft: PlannedRoute
  selection: GpxSelection
  originPath?: string
  targetPath?: string
}): symbol | null {
  clearGpxHandoff()
  if (!userId || !attachListeners()) return null
  const id = Symbol('gpx-handoff')
  pendingHandoff = {
    id,
    sessionRevision: authSession.revision,
    userId,
    draft,
    selection,
    originPath,
    targetPath,
    reachedTarget: false,
  }
  return id
}

export function hasGpxPlannerHandoff() {
  return pendingHandoff !== null
}

export function peekGpxPlannerHandoff(userId: string): PendingGpxHandoff | null {
  if (!pendingHandoff) return null
  if (!userId || pendingHandoff.sessionRevision !== authSession.revision || pendingHandoff.userId !== userId) {
    clearGpxHandoff()
    return null
  }
  return pendingHandoff
}

/** One-time consumption for the exact staged handoff in the active account and session. */
export function consumeGpxPlannerHandoff(id: symbol, userId: string): PendingGpxHandoff | null {
  if (!pendingHandoff) return null
  if (
    pendingHandoff.id !== id ||
    !userId ||
    pendingHandoff.sessionRevision !== authSession.revision ||
    pendingHandoff.userId !== userId
  ) {
    if (pendingHandoff.sessionRevision !== authSession.revision || pendingHandoff.userId !== userId) {
      clearGpxHandoff()
    }
    return null
  }
  const taken = pendingHandoff
  pendingHandoff = null
  detachIfEmpty()
  return taken
}

export function stageGpxReturnSelection({
  userId,
  selection,
  reason,
  originPath = '/map',
  targetPath = '/routes',
}: {
  userId: string
  selection: GpxSelection
  reason: GpxHandoffFailureReason
  originPath?: string
  targetPath?: string
}): symbol | null {
  pendingHandoff = null
  returnSelection = null
  if (!userId || !attachListeners()) return null
  const id = Symbol('gpx-return')
  returnSelection = {
    id,
    sessionRevision: authSession.revision,
    userId,
    selection,
    reason,
    originPath,
    targetPath,
    reachedTarget: false,
  }
  return id
}

/** One-time consumption of a failed handoff's return selection. */
export function consumeGpxReturnSelection(userId: string): GpxReturnSelection | null {
  if (!returnSelection) return null
  if (!userId || returnSelection.sessionRevision !== authSession.revision || returnSelection.userId !== userId) {
    returnSelection = null
    detachIfEmpty()
    return null
  }
  const taken = returnSelection
  returnSelection = null
  detachIfEmpty()
  return taken
}

/** Clears staged handoffs or return selections once navigation leaves the handoff pair. */
export function syncGpxHandoffLocation(pathname: string): void {
  if (pendingHandoff) {
    if (pathname === pendingHandoff.targetPath) {
      pendingHandoff.reachedTarget = true
    } else if (pendingHandoff.reachedTarget || pathname !== pendingHandoff.originPath) {
      pendingHandoff = null
    }
  }
  if (returnSelection) {
    if (pathname === returnSelection.targetPath) {
      returnSelection.reachedTarget = true
    } else if (returnSelection.reachedTarget || pathname !== returnSelection.originPath) {
      returnSelection = null
    }
  }
  detachIfEmpty()
}
