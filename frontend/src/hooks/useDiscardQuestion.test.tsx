import { act, renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { warnsBeforeUnload } from '@/test-utils/warnsBeforeUnload'
import { useDiscardQuestion } from './useDiscardQuestion'

function setup(hasUnsavedChanges: boolean) {
  const close = vi.fn()
  const { result, rerender } = renderHook(props => useDiscardQuestion(props.hasUnsavedChanges, close), {
    initialProps: { hasUnsavedChanges },
  })
  return { result, rerender, close }
}

describe('useDiscardQuestion', () => {
  it('closes at once without unsaved changes', () => {
    const { result, close } = setup(false)
    expect(warnsBeforeUnload()).toBe(false)
    act(() => result.current.requestClose())
    expect(close).toHaveBeenCalledOnce()
    expect(result.current.isAsking).toBe(false)
  })

  it('asks before unsaved changes are lost', () => {
    const { result, close } = setup(true)
    expect(warnsBeforeUnload()).toBe(true)
    act(() => result.current.requestClose())
    expect(result.current.isAsking).toBe(true)

    act(() => result.current.keep())
    expect(result.current.isAsking).toBe(false)
    expect(close).not.toHaveBeenCalled()

    act(() => result.current.requestClose())
    act(() => result.current.discard())
    expect(result.current.isAsking).toBe(false)
    expect(close).toHaveBeenCalledOnce()
  })

  it('stops asking once the changes are saved, also for later ones', () => {
    const { result, rerender, close } = setup(true)
    act(() => result.current.requestClose())
    rerender({ hasUnsavedChanges: false })
    expect(result.current.isAsking).toBe(false)
    rerender({ hasUnsavedChanges: true })
    expect(result.current.isAsking).toBe(false)
    expect(close).not.toHaveBeenCalled()
  })
})
