import { fireEvent, render, screen } from '@testing-library/react'
import { useLayoutEffect } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useUndoShortcuts } from './useUndoShortcuts'

const undo = vi.fn()
const redo = vi.fn()

function Editor({ enabled = true, children }: { enabled?: boolean; children?: React.ReactNode }) {
  useUndoShortcuts({ undo, redo, enabled })
  return <>{children}</>
}

/** Presses the keys and tells whether the browser would still act on them. */
const press = (target: Element, init: KeyboardEventInit) => fireEvent.keyDown(target, init)

beforeEach(() => {
  undo.mockReset()
  redo.mockReset()
})

describe('useUndoShortcuts', () => {
  it.each([
    ['Ctrl', { ctrlKey: true }],
    ['Cmd', { metaKey: true }],
  ])('undoes with %s+Z and redoes with Shift', (_name, modifier) => {
    render(<Editor />)

    expect(press(document.body, { key: 'z', ...modifier })).toBe(false)
    expect(undo).toHaveBeenCalledTimes(1)
    expect(redo).not.toHaveBeenCalled()

    expect(press(document.body, { key: 'Z', shiftKey: true, ...modifier })).toBe(false)
    expect(undo).toHaveBeenCalledTimes(1)
    expect(redo).toHaveBeenCalledTimes(1)
  })

  it('works with caps lock', () => {
    render(<Editor />)

    press(document.body, { key: 'Z', ctrlKey: true })
    press(document.body, { key: 'z', ctrlKey: true, shiftKey: true })

    expect(undo).toHaveBeenCalledTimes(1)
    expect(redo).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['no modifier', { key: 'z' }],
    ['Alt', { key: 'z', ctrlKey: true, altKey: true }],
    ['another key', { key: 'y', ctrlKey: true }],
  ])('ignores %s', (_name, init) => {
    render(<Editor />)

    expect(press(document.body, init)).toBe(true)
    expect(undo).not.toHaveBeenCalled()
  })

  it('ignores a keydown event without a key', () => {
    render(<Editor />)
    const onError = vi.fn((e: ErrorEvent) => e.preventDefault())
    window.addEventListener('error', onError)

    document.body.dispatchEvent(new Event('keydown', { bubbles: true }))

    window.removeEventListener('error', onError)
    expect(onError).not.toHaveBeenCalled()
    expect(undo).not.toHaveBeenCalled()
  })

  it('leaves the keys to text fields, selects and editable content', () => {
    render(
      <Editor>
        <input data-testid="default" />
        <input data-testid="number" type="number" />
        <textarea data-testid="textarea" />
        <select data-testid="select" />
        <div contentEditable suppressContentEditableWarning>
          <b data-testid="editable">text</b>
        </div>
      </Editor>,
    )

    for (const id of ['default', 'number', 'textarea', 'select', 'editable']) {
      expect(press(screen.getByTestId(id), { key: 'z', ctrlKey: true })).toBe(true)
    }
    expect(undo).not.toHaveBeenCalled()
  })

  it('works on controls without text of their own', () => {
    const inputTypes = ['button', 'checkbox', 'color', 'file', 'image', 'radio', 'range', 'reset', 'submit']
    render(
      <Editor>
        {inputTypes.map(type => (
          <input key={type} data-testid={type} type={type} alt="" />
        ))}
        <button data-testid="html-button" />
        <div contentEditable={false} data-testid="fixed" />
      </Editor>,
    )

    for (const id of [...inputTypes, 'html-button', 'fixed']) {
      expect(press(screen.getByTestId(id), { key: 'z', ctrlKey: true })).toBe(false)
    }
    expect(undo).toHaveBeenCalledTimes(inputTypes.length + 2)
  })

  it('does nothing behind an open dialog but works inside of it', () => {
    render(
      <Editor>
        <button data-testid="behind" />
        <div role="dialog" aria-modal="true">
          <button data-testid="inside" />
        </div>
      </Editor>,
    )

    expect(press(screen.getByTestId('behind'), { key: 'z', ctrlKey: true })).toBe(true)
    expect(press(document.body, { key: 'z', ctrlKey: true })).toBe(true)
    expect(undo).not.toHaveBeenCalled()
    expect(press(screen.getByTestId('inside'), { key: 'z', ctrlKey: true })).toBe(false)
    expect(undo).toHaveBeenCalledTimes(1)
  })

  it('does nothing inside a dialog when a second one is open', () => {
    render(
      <Editor>
        <div role="dialog" aria-modal="true">
          <button data-testid="editor" />
        </div>
        <div role="dialog" aria-modal="true" />
      </Editor>,
    )

    expect(press(screen.getByTestId('editor'), { key: 'z', ctrlKey: true })).toBe(true)
    expect(undo).not.toHaveBeenCalled()
  })

  it.each([false, true])('releases the shortcut during the disabling commit (redo: %s)', shiftKey => {
    const browserHandles: boolean[] = []
    function TogglingEditor({ enabled }: { enabled: boolean }) {
      useUndoShortcuts({ undo, redo, enabled })
      useLayoutEffect(() => {
        if (!enabled) {
          const event = new KeyboardEvent('keydown', {
            key: 'z',
            ctrlKey: true,
            shiftKey,
            bubbles: true,
            cancelable: true,
          })
          browserHandles.push(document.body.dispatchEvent(event))
        }
      }, [enabled])
      return null
    }

    const { rerender } = render(<TogglingEditor enabled />)
    rerender(<TogglingEditor enabled={false} />)

    expect(browserHandles).toEqual([true])
    expect(undo).not.toHaveBeenCalled()
    expect(redo).not.toHaveBeenCalled()
  })

  it('does nothing when disabled, unmounted or already handled', () => {
    const { rerender, unmount } = render(<Editor enabled={false} />)
    expect(press(document.body, { key: 'z', ctrlKey: true })).toBe(true)

    rerender(
      <Editor>
        <button data-testid="handled" onKeyDown={e => e.preventDefault()} />
      </Editor>,
    )
    press(screen.getByTestId('handled'), { key: 'z', ctrlKey: true })

    unmount()
    expect(press(document.body, { key: 'z', ctrlKey: true })).toBe(true)
    expect(undo).not.toHaveBeenCalled()
  })
})
