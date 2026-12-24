import { act, fireEvent, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { PlannerStep, useRoutePlanner } from '@/hooks/useRoutePlanner'
import { ToastProvider } from '@/lib/toast'
import { usePlannerUndo } from './usePlannerUndo'

const actions = { undo: vi.fn(), redo: vi.fn() }
const cancelDrag = vi.fn()

/** The planner after `undoStep`, with one undone move. */
function setup({ isDragging, undoStep }: { isDragging: boolean; undoStep: PlannerStep | null }) {
  cancelDrag.mockReturnValue(isDragging)
  const planner = {
    ...actions,
    revision: 3,
    waypoints: [],
    canUndo: undoStep !== null,
    canRedo: true,
    undoStep,
    redoStep: 'moveWaypoint',
  } as unknown as ReturnType<typeof useRoutePlanner>
  const { result } = renderHook(() => usePlannerUndo({ planner, drag: { isDragging, cancelDrag }, enabled: true }), {
    wrapper: ToastProvider,
  })
  return result
}

const UNDO = { key: 'z', ctrlKey: true }
const REDO = { key: 'Z', ctrlKey: true, shiftKey: true }
const press = (key: object) => act(() => void fireEvent.keyDown(document.body, key))
const calls = () => Object.entries(actions).flatMap(([name, action]) => action.mock.calls.map(() => name))

describe('usePlannerUndo', () => {
  beforeEach(() => vi.clearAllMocks())

  it.each(['insertWaypoint', 'removeWaypoint', null] as const)(
    'only ends a drag and keeps the history (last step: %s)',
    undoStep => {
      const controls = setup({ isDragging: true, undoStep })
      expect(controls.current).toMatchObject({
        canUndo: true,
        canRedo: false,
        undoText: 'Rückgängig',
        redoText: 'Wiederholen',
      })
      press(REDO)
      controls.current.onRedo()
      expect(calls()).toEqual([])
      expect(cancelDrag).not.toHaveBeenCalled()

      press(UNDO)
      controls.current.onUndo()
      expect(cancelDrag).toHaveBeenCalledTimes(2)
      expect(calls()).toEqual([])
    },
  )

  it('follows the history without a drag', () => {
    const controls = setup({ isDragging: false, undoStep: 'removeWaypoint' })
    expect(controls.current).toMatchObject({ canUndo: true, canRedo: true, undoText: 'Rückgängig: Punkt gelöscht' })
    press(UNDO)
    press(REDO)
    expect(calls()).toEqual(['undo', 'redo'])
    expect(setup({ isDragging: false, undoStep: null }).current.canUndo).toBe(false)
  })
})
