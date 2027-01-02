import { fireEvent, render } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { useShortcut } from './useShortcut'

const onPress = vi.fn<(e: KeyboardEvent) => void>()
const onRelease = vi.fn()
const KEYS = { key: 'Z', code: 'KeyY', ctrlKey: true, shiftKey: true }

function Holder({ enabled = true }: { enabled?: boolean }) {
  useShortcut('redo', { onPress, onRelease, enabled })
  return null
}

beforeEach(() => {
  onPress.mockReset()
  onRelease.mockReset()
})

it.each([
  ['the letter', { key: 'Z', code: 'KeyY', ctrlKey: true, shiftKey: true }],
  ['Shift', { key: 'Shift', code: 'ShiftLeft', ctrlKey: true }],
  ['Ctrl', { key: 'Control', code: 'ControlRight', shiftKey: true }],
])('reports the release once, when %s comes up first', (_name, up) => {
  const { rerender } = render(<Holder />)
  fireEvent.keyDown(document.body, KEYS)
  rerender(<Holder />)
  fireEvent.keyUp(document.body, { key: 'a', code: 'KeyA' })
  expect(onRelease).not.toHaveBeenCalled()

  fireEvent.keyUp(document.body, up)
  fireEvent.keyUp(document.body, { key: 'Control', code: 'ControlLeft' })
  expect(onPress).toHaveBeenCalledTimes(1)
  expect(onRelease).toHaveBeenCalledTimes(1)
})

it('reports the release when Cmd comes up, as a Mac never sends that of the letter', () => {
  render(<Holder />)
  fireEvent.keyDown(document.body, { key: 'z', code: 'KeyZ', metaKey: true, shiftKey: true })
  fireEvent.keyUp(document.body, { key: 'Meta', code: 'MetaLeft' })
  expect(onRelease).toHaveBeenCalledTimes(1)
})

it('marks repeated presses and releases when the window loses the keyboard', () => {
  render(<Holder />)
  fireEvent.keyDown(document.body, KEYS)
  fireEvent.keyDown(document.body, { ...KEYS, repeat: true })
  expect(onPress.mock.calls.map(([e]) => e.repeat)).toEqual([false, true])

  fireEvent.blur(window)
  expect(onRelease).toHaveBeenCalledTimes(1)
})

it('leaves the keys to the browser while it is off', () => {
  render(<Holder enabled={false} />)
  expect(fireEvent.keyDown(document.body, KEYS)).toBe(true)
  fireEvent.keyUp(document.body, KEYS)
  expect(onPress).not.toHaveBeenCalled()
  expect(onRelease).not.toHaveBeenCalled()
})

it('keeps swallowing the letter that is still down after Ctrl is up', () => {
  render(<Holder />)
  fireEvent.keyDown(document.body, KEYS)
  fireEvent.keyUp(document.body, { key: 'Control', code: 'ControlLeft', shiftKey: true })

  expect(fireEvent.keyDown(document.body, { key: 'Z', code: 'KeyY', shiftKey: true, repeat: true })).toBe(false)
  fireEvent.keyUp(document.body, { key: 'Z', code: 'KeyY', shiftKey: true })
  expect(fireEvent.keyDown(document.body, { key: 'Z', code: 'KeyY', shiftKey: true })).toBe(true)
  expect(onPress).toHaveBeenCalledTimes(1)
  expect(onRelease).toHaveBeenCalledTimes(1)
})

it.each(['switched off', 'removed'])('reports the release when it is %s while held', how => {
  const { rerender, unmount } = render(<Holder />)
  fireEvent.keyDown(document.body, KEYS)
  if (how === 'removed') unmount()
  else rerender(<Holder enabled={false} />)
  expect(onRelease).toHaveBeenCalledTimes(1)
})

it('takes a second press without a keyup as a new one', () => {
  render(<Holder />)
  fireEvent.keyDown(document.body, KEYS)
  fireEvent.keyDown(document.body, KEYS)
  expect(onPress).toHaveBeenCalledTimes(2)
  expect(onRelease).toHaveBeenCalledTimes(1)
})
