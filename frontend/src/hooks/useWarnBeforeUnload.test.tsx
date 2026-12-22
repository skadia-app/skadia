import { renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { useWarnBeforeUnload } from './useWarnBeforeUnload'

/** Whether leaving the page would ask first. */
function leavingAsks() {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}

describe('useWarnBeforeUnload', () => {
  it('asks before leaving only while there is something to lose', () => {
    const { rerender, unmount } = renderHook(({ active }) => useWarnBeforeUnload(active), {
      initialProps: { active: false },
    })
    expect(leavingAsks()).toBe(false)

    rerender({ active: true })
    expect(leavingAsks()).toBe(true)

    rerender({ active: false })
    expect(leavingAsks()).toBe(false)

    rerender({ active: true })
    unmount()
    expect(leavingAsks()).toBe(false)
  })
})
