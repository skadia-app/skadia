import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useTabLeader } from './useTabLeader'

describe('useTabLeader on plain HTTP', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    // Outside secure contexts browsers offer getRandomValues, but no randomUUID.
    const webCrypto = globalThis.crypto
    vi.stubGlobal('crypto', { getRandomValues: webCrypto.getRandomValues.bind(webCrypto) })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('renders and takes the lead', () => {
    const { result, unmount } = renderHook(() => useTabLeader('skadia-events-test'))
    act(() => {
      vi.advanceTimersByTime(1100)
    })
    expect(result.current.isLeader).toBe(true)
    unmount()
  })
})
