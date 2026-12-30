import { useLayoutEffect } from 'react'

interface UndoShortcutOptions {
  undo: () => void
  redo: () => void
  enabled: boolean
}

/**
 * Ctrl+Z and Ctrl+Shift+Z, or Cmd on a Mac, for the editor that is currently in
 * use. Text fields keep the keys, and an open modal dialog blocks them for
 * everything behind it. An editor that is itself modal must keep the focus inside.
 */
export function useUndoShortcuts({ undo, redo, enabled }: UndoShortcutOptions) {
  useLayoutEffect(() => {
    if (!enabled) return
    const handler = (e: KeyboardEvent) => {
      if (e.defaultPrevented || !isShortcut(e)) return
      if (hasOwnUndo(e.target) || isBehindDialog(e.target)) return
      e.preventDefault()
      if (e.shiftKey) redo()
      else undo()
    }
    document.addEventListener('keydown', handler)
    return () => document.removeEventListener('keydown', handler)
  }, [undo, redo, enabled])
}

function isShortcut(e: KeyboardEvent): boolean {
  // AltGr reports Ctrl and Alt together. The modifiers come first: autofill can
  // send a keydown event without a key.
  return (e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'z'
}

const INPUTS_WITHOUT_TEXT = new Set([
  'button',
  'checkbox',
  'color',
  'file',
  'image',
  'radio',
  'range',
  'reset',
  'submit',
])

/** Whether the browser undoes typing there, or the keys belong to the control. */
export function hasOwnUndo(target: EventTarget | null): boolean {
  if (target instanceof HTMLInputElement) return !INPUTS_WITHOUT_TEXT.has(target.type)
  if (target instanceof HTMLTextAreaElement || target instanceof HTMLSelectElement) return true
  if (!(target instanceof Element)) return false
  const editable = target.closest('[contenteditable]')
  return editable !== null && editable.getAttribute('contenteditable') !== 'false'
}

function isBehindDialog(target: EventTarget | null): boolean {
  return Array.from(document.querySelectorAll('[aria-modal="true"]')).some(
    dialog => !(target instanceof Node && dialog.contains(target)),
  )
}
