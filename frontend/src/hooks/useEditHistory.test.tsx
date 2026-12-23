import { StrictMode } from 'react'
import { act, renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { useEditHistory } from './useEditHistory'

const render = () =>
  renderHook(() => useEditHistory<string, 'set' | 'drag'>(() => 'start', 20), { wrapper: StrictMode })

describe('useEditHistory', () => {
  it('lets actions in a row see the latest value before React renders', () => {
    const { result } = render()

    act(() => {
      const { commit, getValue, getRevision } = result.current
      commit(`${getValue()} a`, 'set')
      commit(`${getValue()} b`, 'set')
      expect(getValue()).toBe('start a b')
      expect(getRevision()).toBeGreaterThan(result.current.revision)
    })

    expect(result.current.value).toBe('start a b')
    expect(result.current.revision).toBe(result.current.getRevision())
    act(() => void result.current.undo())
    expect(result.current.value).toBe('start a')
  })

  it('exposes what undo and redo would do', () => {
    const { result } = render()
    expect(result.current).toMatchObject({ canUndo: false, canRedo: false, undoLabel: null, redoLabel: null })

    act(() => result.current.commit('a', 'set'))
    expect(result.current).toMatchObject({ canUndo: true, canRedo: false, undoLabel: 'set', redoLabel: null })

    act(() => void result.current.undo())
    expect(result.current).toMatchObject({ canUndo: false, canRedo: true, undoLabel: null, redoLabel: 'set' })
  })

  it('reports whether undo and redo changed the value', () => {
    const { result } = render()
    const run = (action: 'undo' | 'redo') => {
      let changed: boolean | undefined
      act(() => {
        changed = result.current[action]()
      })
      return changed
    }

    expect(run('undo')).toBe(false)
    expect(run('redo')).toBe(false)
    act(() => result.current.commit('a', 'set'))
    expect(run('undo')).toBe(true)
    expect(run('redo')).toBe(true)
    act(() => result.current.begin('drag'))
    expect(run('undo')).toBe(false)
    expect(result.current.undoLabel).toBe('set')
  })

  it('covers open steps, merged steps, background changes and starting over', () => {
    const { result } = render()

    act(() => {
      result.current.begin('drag')
      result.current.change('b')
      result.current.finish()
    })
    expect(result.current).toMatchObject({ value: 'b', undoLabel: 'drag' })

    act(() => {
      result.current.begin('drag')
      result.current.change('c')
      result.current.cancel()
    })
    expect(result.current.value).toBe('b')

    act(() => {
      result.current.commit('n1', 'set', 'nudge')
      result.current.commit('n2', 'set', 'nudge')
    })
    const { revision } = result.current
    act(() => result.current.patch(value => `${value}!`))
    expect(result.current).toMatchObject({ value: 'n2!', revision })
    act(() => void result.current.undo())
    expect(result.current.value).toBe('b!')

    act(() => result.current.reset(next => `loaded ${next}`))
    expect(result.current).toMatchObject({ canUndo: false, canRedo: false })
    expect(result.current.value).toBe(`loaded ${result.current.revision}`)
    expect(result.current.revision).toBeGreaterThan(revision)
  })

  it('tells whether a step is still open', () => {
    const { result } = render()
    const { isStepOpen, begin, change, finish, cancel } = result.current
    expect(isStepOpen()).toBe(false)

    act(() => {
      begin('drag')
      change('moved')
      expect(isStepOpen()).toBe(true)
      finish()
    })
    expect(isStepOpen()).toBe(false)

    act(() => {
      begin('drag')
      cancel()
    })
    expect(isStepOpen()).toBe(false)
  })

  it('keeps its functions across renders', () => {
    const { result } = render()
    const { commit, undo, patch, getValue } = result.current

    act(() => commit('a', 'set'))

    expect(result.current.commit).toBe(commit)
    expect(result.current.undo).toBe(undo)
    expect(result.current.patch).toBe(patch)
    expect(result.current.getValue).toBe(getValue)
  })
})
