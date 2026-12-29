import { useSyncExternalStore } from 'react'

// Only the session generation is shared. Rotating it invalidates tab snapshots
// whose documents were unloaded or frozen when the logout was broadcast.
const GENERATION = 'skadia-ruler-generation'
const PREFIX = 'skadia-map-ruler:'
let generation: string | null = null
let account: string | null | undefined
let revision = 0
const subscribers = new Set<() => void>()

function subscribe(callback: () => void) {
  subscribers.add(callback)
  return () => subscribers.delete(callback)
}

export function useMeasurementRevision() {
  return useSyncExternalStore(subscribe, () => revision)
}

function matchesAccount(userId: string) {
  return userId.trim().length > 0 && (account === undefined || userId === account)
}

function keyFor(id: string, userId: string) {
  return `${PREFIX}${id}:${userId}`
}

// Check keys alone, without loading coordinates before the profile is known.
function prune(id: string | null, owner?: string | null): boolean {
  try {
    for (let i = sessionStorage.length - 1; i >= 0; i--) {
      const key = sessionStorage.key(i)
      if (!key?.startsWith(PREFIX)) continue
      if (id && (owner ? key === keyFor(id, owner) : key.startsWith(keyFor(id, '')))) continue
      sessionStorage.removeItem(key)
    }
    return true
  } catch {
    return false
  }
}

// A missing generation cannot identify a session, even on first use.
// Establish it at sign-in or cookie restoration, never on a measurement write.
function rotateGeneration(onlyIfMissing = false) {
  try {
    if (onlyIfMissing && localStorage.getItem(GENERATION)) return
    localStorage.setItem(GENERATION, crypto.getRandomValues(new Uint32Array(4)).join('-'))
  } catch {
    // Removing an existing key can still invalidate a session at quota.
    try {
      localStorage.removeItem(GENERATION)
    } catch {
      // Storage is disabled. The tab still drops its own data below.
    }
  }
}

function checkGeneration() {
  let current: string | null
  try {
    current = localStorage.getItem(GENERATION)
  } catch {
    return
  }
  const changed = generation !== null && generation !== current
  generation = current
  prune(current, account)
  if (changed) {
    // The access token can have the same subject after a missed logout.
    revision++
    for (const callback of subscribers) callback()
  }
}

export function initMeasurementSync() {
  window.addEventListener?.('storage', event => {
    if (event.key === GENERATION || event.key === null) checkGeneration()
  })
  window.addEventListener?.('pageshow', checkGeneration)
  document.addEventListener('visibilitychange', checkGeneration)
  checkGeneration()
}

export function updateMeasurementAccount(userId: string | null, invalidate: boolean) {
  account = userId
  if (invalidate || userId) rotateGeneration(!invalidate)
  if (invalidate || !userId) {
    generation = null
    prune(null)
  } else {
    checkGeneration()
  }
}

export function measurementKey(userId: string, create: boolean): string | null {
  if (!matchesAccount(userId)) return null
  const current = localStorage.getItem(GENERATION)
  if (!create) return current ? keyFor(current, userId) : null
  if (generation !== null && generation !== current) {
    checkGeneration()
    return null
  }
  if (!current) return null
  generation = current
  return prune(current, userId) ? keyFor(current, userId) : null
}

export function clearMeasurement(userId: string): boolean {
  return matchesAccount(userId) && prune(null)
}
