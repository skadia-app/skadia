import { useEffect, useRef } from 'react'
import { useDiscardQuestion } from '@/hooks/useDiscardQuestion'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'

/** In a text field Escape belongs to the field. */
export function isTextField(target: EventTarget | null): boolean {
  return hasOwnUndo(target) && !(target instanceof HTMLSelectElement)
}

interface EscapeSteps {
  /** Closes the details that cover the map, also from a text field in them. Null while they do not. */
  closeSheet?: (() => void) | null
  /** Closes another dialog of the editor, if one is open. */
  cancelDialog?: (() => void) | null
  /** Ends what is going on in the editor. Tells whether there was anything. */
  stepBack?: () => boolean
}

/** Keeps the focus inside of the element with the returned ref. */
function useFocusTrap() {
  const rootRef = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    const trap = (e: KeyboardEvent) => {
      if (e.key !== 'Tab') return
      const root = rootRef.current
      if (!root) return
      // `:disabled` also covers controls in a disabled fieldset, which have no attribute of their own.
      // On a phone the closed details are hidden, and the open ones cover controls, which are inert then.
      const focusable = Array.from(
        root.querySelectorAll<HTMLElement>('a[href], button, textarea, input, select, [tabindex]:not([tabindex="-1"])'),
      ).filter(el => !el.matches(':disabled') && !el.closest('[inert]') && (el.checkVisibility?.() ?? true))
      if (focusable.length === 0) return
      const first = focusable[0]
      const last = focusable[focusable.length - 1]
      const active = document.activeElement as HTMLElement | null
      const outside = !root.contains(active)
      if (e.shiftKey && (outside || active === first)) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && (outside || active === last)) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', trap)
    return () => window.removeEventListener('keydown', trap)
  }, [])
  return rootRef
}

export function useSegmentDismissal(
  isDirty: boolean,
  onClose: () => void,
  { cancelDialog, closeSheet, stepBack }: EscapeSteps = {},
) {
  const { isAsking, requestClose, keep, discard } = useDiscardQuestion(isDirty, onClose)

  useEffect(() => {
    // Each press does one thing, the first that applies.
    const h = (e: KeyboardEvent) => {
      // A key held down is still the same press.
      if (e.key !== 'Escape' || e.defaultPrevented || e.repeat) return
      const closeTopmost = isAsking ? keep : (cancelDialog ?? closeSheet)
      if (closeTopmost) closeTopmost()
      else if (!isTextField(e.target) && !stepBack?.()) requestClose()
    }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [requestClose, isAsking, keep, cancelDialog, closeSheet, stepBack])

  // ── Body-scroll-lock (B2) ────────────────────────────────────────────────
  useEffect(() => {
    const prev = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.body.style.overflow = prev
    }
  }, [])

  const modalRootRef = useFocusTrap()

  return { modalRootRef, isAsking, requestClose, keep, discard }
}
