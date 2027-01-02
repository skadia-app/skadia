import { useLayoutEffect, useRef } from 'react'
import { matchesShortcut } from '@/lib/shortcuts/bindings'
import type { ShortcutId } from '@/lib/shortcuts/list'
import { useCurrentUserId } from '@/providers/UserProvider'

interface ShortcutHandlers {
  /** While the keys are held, the browser sends further presses with `repeat`. */
  onPress: (e: KeyboardEvent) => void
  /** The first key of the combination is up again, or the shortcut can no longer be held. */
  onRelease?: () => void
  /** Off leaves the keys to the browser. */
  enabled: boolean
  /** Says no where the keys belong to the focused element. */
  accepts?: (target: EventTarget | null) => boolean
}

/** Calls back when the keys of a shortcut from the central list are pressed. */
export function useShortcut(id: ShortcutId, handlers: ShortcutHandlers) {
  const userId = useCurrentUserId()
  const latest = useRef(handlers)
  useLayoutEffect(() => {
    latest.current = handlers
  })

  const { enabled } = handlers
  useLayoutEffect(() => {
    if (!enabled) return
    return watchKeys({
      isMeant: e =>
        !e.defaultPrevented && matchesShortcut(id, e, userId) && latest.current.accepts?.(e.target) !== false,
      onPress: e => latest.current.onPress(e),
      onRelease: () => latest.current.onRelease?.(),
    })
  }, [id, userId, enabled])
}

interface KeyWatch {
  isMeant: (e: KeyboardEvent) => boolean
  onPress: (e: KeyboardEvent) => void
  onRelease: () => void
}

/** Returns how to stop, which also ends a press that is still held. */
function watchKeys({ isMeant, onPress, onRelease }: KeyWatch): () => void {
  let held: KeyboardEvent | null = null
  // Outlasts `held`: with Ctrl already up, the key that is still down would type into the field.
  let keyDown = ''

  const release = () => {
    if (!held) return
    held = null
    onRelease()
  }
  const onKeyDown = (e: KeyboardEvent) => {
    const meant = isMeant(e)
    const stillDown = e.repeat && keyDown !== '' && e.code === keyDown
    if (meant || stillDown) e.preventDefault()
    if (!e.repeat) {
      // On a Mac, the letter's keyup never comes while Cmd is down.
      release()
      keyDown = meant ? e.code : ''
      held = meant ? e : null
    }
    if (meant) onPress(e)
  }
  const onKeyUp = (e: KeyboardEvent) => {
    if (e.code === keyDown) keyDown = ''
    if (held && (e.code === held.code || isModifierOf(held, e.key))) release()
  }
  const onBlur = () => {
    keyDown = ''
    release()
  }

  document.addEventListener('keydown', onKeyDown)
  window.addEventListener('keyup', onKeyUp, true)
  window.addEventListener('blur', onBlur)
  return () => {
    document.removeEventListener('keydown', onKeyDown)
    window.removeEventListener('keyup', onKeyUp, true)
    window.removeEventListener('blur', onBlur)
    release()
  }
}

function isModifierOf(press: KeyboardEvent, key: string): boolean {
  return (
    (key === 'Control' && press.ctrlKey) ||
    (key === 'Meta' && press.metaKey) ||
    (key === 'Alt' && press.altKey) ||
    (key === 'Shift' && press.shiftKey)
  )
}
