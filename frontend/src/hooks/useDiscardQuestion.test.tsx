import { act, renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { warnsBeforeUnload } from '@/test-utils/warnsBeforeUnload'
import { useDiscardQuestion, type DiscardQuestionOptions } from './useDiscardQuestion'

function setup(hasUnsavedChanges: boolean, options?: DiscardQuestionOptions) {
  const close = vi.fn()
  const { result, rerender } = renderHook(
    props => useDiscardQuestion<string>(props.hasUnsavedChanges, close, props.options),
    {
      initialProps: { hasUnsavedChanges, options },
    },
  )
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
    expect(result.current.mode).toBe('close')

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
    rerender({ hasUnsavedChanges: false, options: undefined })
    expect(result.current.isAsking).toBe(false)
    rerender({ hasUnsavedChanges: true, options: undefined })
    expect(result.current.isAsking).toBe(false)
    expect(close).not.toHaveBeenCalled()
  })

  it('switches immediately when unprotected, and asks with 3 paths when protected', async () => {
    const onSaveBeforeSwitch = vi.fn<() => Promise<boolean>>()
    const { result, rerender } = setup(false, { hasProtectedSwitch: false, onSaveBeforeSwitch })
    const apply = vi.fn()
    const onCancel = vi.fn()

    let accepted = false
    act(() => {
      accepted = result.current.requestSwitch({ target: 'draft-1', apply, onCancel })
    })
    expect(accepted).toBe(true)
    expect(apply).toHaveBeenCalledWith('draft-1')
    expect(result.current.isAsking).toBe(false)

    // Now protected (e.g. redoable or unsaved activity draft), even though hasUnsavedChanges is false.
    rerender({ hasUnsavedChanges: false, options: { hasProtectedSwitch: true, onSaveBeforeSwitch } })
    apply.mockClear()

    act(() => {
      accepted = result.current.requestSwitch({ target: 'draft-2', apply, onCancel })
    })
    expect(accepted).toBe(true)
    expect(result.current.isAsking).toBe(true)
    expect(result.current.mode).toBe('switch')
    expect(apply).not.toHaveBeenCalled()

    // Reject a second concurrent switch while deciding.
    const secondApply = vi.fn()
    act(() => {
      accepted = result.current.requestSwitch({ target: 'draft-3', apply: secondApply })
    })
    expect(accepted).toBe(false)
    expect(secondApply).not.toHaveBeenCalled()

    // Cancel returns to caller via onCancel.
    act(() => result.current.keep())
    expect(onCancel).toHaveBeenCalledOnce()
    expect(result.current.isAsking).toBe(false)

    // Save path: only switches when save succeeds and guard holds.
    onSaveBeforeSwitch.mockResolvedValueOnce(false)
    act(() => {
      result.current.requestSwitch({ target: 'draft-2', apply, onCancel })
    })
    await act(async () => {
      await result.current.saveAndSwitch()
    })
    expect(apply).not.toHaveBeenCalled()
    expect(onCancel).toHaveBeenCalledTimes(2)

    onSaveBeforeSwitch.mockResolvedValueOnce(true)
    let guardOk = false
    act(() => {
      result.current.requestSwitch({ target: 'draft-2', apply, onCancel, guard: () => guardOk })
    })
    // Guard failed immediately on requestSwitch!
    expect(result.current.isAsking).toBe(false)
    expect(onCancel).toHaveBeenCalledTimes(3)

    guardOk = true
    act(() => {
      result.current.requestSwitch({ target: 'draft-2', apply, onCancel, guard: () => guardOk })
    })
    await act(async () => {
      await result.current.saveAndSwitch()
    })
    expect(apply).toHaveBeenCalledWith('draft-2')
  })

  it('re-checks guard right before discard applies a switch', () => {
    const { result } = setup(true, { hasProtectedSwitch: true })
    let valid = true
    const apply = vi.fn()
    const onCancel = vi.fn()

    act(() => {
      result.current.requestSwitch({ target: 'draft-x', apply, onCancel, guard: () => valid })
    })
    valid = false
    act(() => result.current.discard())
    expect(apply).not.toHaveBeenCalled()
    expect(onCancel).toHaveBeenCalledOnce()
  })
})
