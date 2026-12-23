import { renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { warnsBeforeUnload } from '@/test-utils/warnsBeforeUnload'
import { useWarnBeforeUnload } from './useWarnBeforeUnload'

describe('useWarnBeforeUnload', () => {
  it('asks before leaving only while there is something to lose', () => {
    const { rerender, unmount } = renderHook(({ active }) => useWarnBeforeUnload(active), {
      initialProps: { active: false },
    })
    expect(warnsBeforeUnload()).toBe(false)

    rerender({ active: true })
    expect(warnsBeforeUnload()).toBe(true)

    rerender({ active: false })
    expect(warnsBeforeUnload()).toBe(false)

    rerender({ active: true })
    unmount()
    expect(warnsBeforeUnload()).toBe(false)
  })
})
