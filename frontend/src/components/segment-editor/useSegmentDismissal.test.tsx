import { renderHook } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { useSegmentDismissal } from './useSegmentDismissal'

it('asks before the page is left while the segment has unsaved changes', () => {
  const { rerender } = renderHook(({ isDirty }) => useSegmentDismissal(isDirty, vi.fn()), {
    initialProps: { isDirty: true },
  })
  const leave = () => window.dispatchEvent(new Event('beforeunload', { cancelable: true }))

  expect(leave()).toBe(false)
  rerender({ isDirty: false })
  expect(leave()).toBe(true)
})
