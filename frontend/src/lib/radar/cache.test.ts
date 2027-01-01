import { expect, it, vi } from 'vitest'
import { ByteCache, SharedReads } from './cache'

it('evicts the least recently used bytes, including after replacement', () => {
  const cache = new ByteCache<string>(1024)
  cache.put('large', 'first', 600)
  cache.put('small', 'second', 100)
  expect(cache.get('large')).toBe('first')
  cache.put('last', 'third', 100)
  expect(cache.get('small')).toBeUndefined()
  cache.put('large', 'fourth', 100)
  cache.put('more', 'fifth', 400)
  expect(cache.get('large')).toBe('fourth')
  expect(cache.get('last')).toBe('third')
  cache.put('oversize', 'sixth', 1025)
  expect(cache.get('oversize')).toBeUndefined()
})

it('aborts only after the last tile leaves and does not cache a late result', async () => {
  const reads = new SharedReads<number>(1024)
  const a = new AbortController(),
    b = new AbortController()
  let release!: (n: number) => void
  const load = vi.fn(
    (_signal: AbortSignal) =>
      new Promise<number>(resolve => {
        release = resolve
      }),
  )
  const first = reads.read('block', a.signal, 10, load)
  const other = reads.read('block', b.signal, 10, load)
  a.abort()
  await expect(first).rejects.toMatchObject({ name: 'AbortError' })
  expect(load).toHaveBeenCalledTimes(1)
  expect(load.mock.calls[0][0].aborted).toBe(false)
  b.abort()
  await expect(other).rejects.toMatchObject({ name: 'AbortError' })
  expect(load.mock.calls[0][0].aborted).toBe(true)
  release(1)
  const next = () => reads.read('block', new AbortController().signal, 10, async () => 2)
  expect(await next()).toBe(2)
  expect(await next()).toBe(2)
})
