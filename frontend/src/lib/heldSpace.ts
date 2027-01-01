/** The space bar, held to move a map whose dragging does something else. */
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'

export interface HeldSpace {
  isHeld: () => boolean
  detach: () => void
}

export interface HeldSpaceOptions {
  /** Whether holding the space bar has a meaning at the moment. */
  enabled: () => boolean
  isPointerOverMap: () => boolean
  onChange: (held: boolean) => void
}

/** Enter and the space bar press the control that has the focus. */
export function isPressable(target: EventTarget | null): boolean {
  return target instanceof Element && target.closest('button, a[href], input, summary') !== null
}

/**
 * The space bar belongs to the map only while the pointer is above it. It stays with text fields, and with a control
 * that was reached by keyboard. One that was just clicked still has the focus, but is not meant.
 */
export function attachHeldSpace({ enabled, isPointerOverMap, onChange }: HeldSpaceOptions): HeldSpace {
  let held = false
  // Browsers differ on `:focus-visible` while the space bar is pressed after a click.
  let lastInputWasKey = false
  let focusedByKey = document.activeElement?.matches(':focus-visible') ?? false

  const change = (next: boolean) => {
    if (held === next) return
    held = next
    onChange(held)
  }
  const isForMap = (e: KeyboardEvent) =>
    enabled() &&
    !e.ctrlKey &&
    !e.metaKey &&
    !e.altKey &&
    (held || isPointerOverMap()) &&
    !hasOwnUndo(e.target) &&
    !(focusedByKey && isPressable(e.target))

  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key !== ' ') lastInputWasKey = true
    else if (isForMap(e)) {
      // Neither presses a button nor scrolls.
      e.preventDefault()
      e.stopPropagation()
      change(true)
    }
  }
  const onKeyUp = (e: KeyboardEvent) => {
    if (e.key !== ' ' || !held) return
    e.preventDefault()
    change(false)
  }
  const onPointerDown = () => {
    lastInputWasKey = false
    focusedByKey = false
  }
  const onFocusIn = () => {
    focusedByKey = lastInputWasKey
  }
  // The release would go to another window.
  const onBlur = () => change(false)

  window.addEventListener('keydown', onKeyDown, true)
  window.addEventListener('keyup', onKeyUp, true)
  window.addEventListener('pointerdown', onPointerDown, true)
  window.addEventListener('focusin', onFocusIn, true)
  window.addEventListener('blur', onBlur)
  return {
    isHeld: () => held,
    detach: () => {
      change(false)
      window.removeEventListener('keydown', onKeyDown, true)
      window.removeEventListener('keyup', onKeyUp, true)
      window.removeEventListener('pointerdown', onPointerDown, true)
      window.removeEventListener('focusin', onFocusIn, true)
      window.removeEventListener('blur', onBlur)
    },
  }
}
