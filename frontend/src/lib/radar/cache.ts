/** Bound retained bytes, including entries without any data for the area. */
export class ByteCache<T> {
  private entries = new Map<string, { value: T; bytes: number }>()
  private size = 0

  constructor(private readonly limit: number) {}

  get(key: string) {
    const entry = this.entries.get(key)
    if (!entry) return
    this.entries.delete(key)
    this.entries.set(key, entry)
    return entry.value
  }

  put(key: string, value: T, bytes: number) {
    bytes += 128
    const old = this.entries.get(key)
    if (old) {
      this.size -= old.bytes
      this.entries.delete(key)
    }
    if (bytes > this.limit) return
    while (this.size + bytes > this.limit) {
      const oldest = this.entries.keys().next().value!
      this.size -= this.entries.get(oldest)!.bytes
      this.entries.delete(oldest)
    }
    this.entries.set(key, { value, bytes })
    this.size += bytes
  }
}

interface Pending<T> {
  controller: AbortController
  users: number
  promise: Promise<T>
}

/** A cancelled tile releases only its own interest in a shared request. */
export class SharedReads<T> {
  private cache: ByteCache<T>
  private pending = new Map<string, Pending<T>>()

  constructor(limit: number) {
    this.cache = new ByteCache(limit)
  }

  async read(key: string, signal: AbortSignal, bytes: number, load: (signal: AbortSignal) => Promise<T>): Promise<T> {
    signal.throwIfAborted()
    const hit = this.cache.get(key)
    if (hit !== undefined) return hit
    let read = this.pending.get(key)
    if (!read) {
      const controller = new AbortController()
      const promise = load(controller.signal)
        .then(result => {
          controller.signal.throwIfAborted()
          this.cache.put(key, result, bytes)
          return result
        })
        .finally(() => {
          if (this.pending.get(key)?.controller === controller) this.pending.delete(key)
        })
      read = { controller, promise, users: 0 }
      this.pending.set(key, read)
    }
    read.users++
    return new Promise<T>((resolve, reject) => {
      function cancel() {
        reject(signal.reason)
      }
      signal.addEventListener('abort', cancel, { once: true })
      read.promise.then(resolve, reject).finally(() => signal.removeEventListener('abort', cancel))
    }).finally(() => {
      if (--read.users === 0 && this.pending.get(key) === read) {
        this.pending.delete(key)
        read.controller.abort()
      }
    })
  }
}
