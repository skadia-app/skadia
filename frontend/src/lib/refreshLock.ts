// Some browsers expose IndexedDB but no Web Locks outside secure contexts.
// A short read/write transaction arbitrates each attempt across tabs. Never
// persist a credential, and never keep a transaction open during a fetch.
const leaseMs = 15_000 // Longer than the refresh request timeout.

function changeLease(db: IDBDatabase, owner: string, release: boolean): Promise<boolean> {
  return new Promise((resolve, reject) => {
    const tx = db.transaction('locks', 'readwrite')
    const store = tx.objectStore('locks')
    const request = store.get('refresh')
    let acquired = false
    request.onsuccess = () => {
      const current = request.result
      if (release) {
        if (current?.owner === owner) store.delete('refresh')
        return
      }
      const now = Date.now()
      if (current && current.until > now && current.until <= now + leaseMs) return
      store.put({ owner, until: now + leaseMs }, 'refresh')
      acquired = true
    }
    tx.oncomplete = () => resolve(acquired)
    tx.onabort = () => reject(tx.error)
  })
}

async function acquireLease(signal: AbortSignal): Promise<() => Promise<void>> {
  const db = await new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open('skadia-auth', 1)
    request.onupgradeneeded = () => request.result.createObjectStore('locks')
    request.onerror = () => reject(request.error)
    request.onsuccess = () => resolve(request.result)
  })
  const owner = crypto.getRandomValues(new Uint32Array(4)).join('-')
  try {
    while (!signal.aborted) {
      if (await changeLease(db, owner, false)) {
        return async () => {
          try {
            await changeLease(db, owner, true)
          } finally {
            db.close()
          }
        }
      }
      await new Promise(resolve => setTimeout(resolve, 100))
    }
    throw signal.reason
  } catch (error) {
    db.close()
    throw error
  }
}

export async function withRefreshLock<T>(signal: AbortSignal, rotate: () => Promise<T>): Promise<T> {
  if (navigator.locks) return navigator.locks.request('skadia-auth-refresh', rotate)
  // Storage may be completely unavailable. Fall back to the in-tab guard.
  const release = typeof indexedDB === 'undefined' ? undefined : await acquireLease(signal).catch(() => undefined)
  try {
    return await rotate()
  } finally {
    // A failed cleanup expires by itself. Never replay a completed rotation.
    await release?.().catch(() => undefined)
  }
}
