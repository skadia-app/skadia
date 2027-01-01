import { fireEvent } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { attachHeldSpace, type HeldSpace } from './heldSpace'

const state = { enabled: true, overMap: true }
let button: HTMLButtonElement
let field: HTMLInputElement
let space: HeldSpace
const onChange = vi.fn()

beforeEach(() => {
  Object.assign(state, { enabled: true, overMap: true })
  onChange.mockClear()
  button = document.body.appendChild(document.createElement('button'))
  field = document.body.appendChild(document.createElement('input'))
  space = attachHeldSpace({ enabled: () => state.enabled, isPointerOverMap: () => state.overMap, onChange })
})
afterEach(() => {
  space.detach()
  document.body.replaceChildren()
})

/** Tells whether the browser would still do what the key usually does. */
const press = (target: Element = document.body, init: KeyboardEventInit = {}) =>
  fireEvent.keyDown(target, { key: ' ', ...init })
const release = () => fireEvent.keyUp(document.body, { key: ' ' })

describe('the held space bar', () => {
  it('is held until it is released and presses nothing', () => {
    expect(press()).toBe(false)
    expect(press(document.body, { repeat: true })).toBe(false)
    expect(space.isHeld()).toBe(true)
    release()
    expect(space.isHeld()).toBe(false)
    expect(onChange.mock.calls).toEqual([[true], [false]])
  })

  it('counts as released when the window loses the focus', () => {
    press()
    fireEvent.blur(window)
    expect(space.isHeld()).toBe(false)
  })

  it('does not press a button that was just clicked', () => {
    fireEvent.pointerDown(button)
    button.focus()
    expect(press(button)).toBe(false)
    expect(space.isHeld()).toBe(true)
  })

  it('presses a button that was reached by keyboard', () => {
    fireEvent.keyDown(document.body, { key: 'Tab' })
    button.focus()
    expect(press(button)).toBe(true)
    expect(space.isHeld()).toBe(false)
    // A click there means the button in a different way.
    fireEvent.pointerDown(button)
    expect(press(button)).toBe(false)
  })

  it.each<[string, () => void, () => boolean]>([
    ['in a text field', () => {}, () => press(field)],
    ['beside the map', () => void Object.assign(state, { overMap: false }), () => press()],
    ['while it has no meaning', () => void Object.assign(state, { enabled: false }), () => press()],
    ['together with Ctrl', () => {}, () => press(document.body, { ctrlKey: true })],
  ])('keeps its usual meaning %s', (_, prepare, act) => {
    prepare()
    expect(act()).toBe(true)
    expect(space.isHeld()).toBe(false)
  })
})
