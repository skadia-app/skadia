import { useCallback, useEffect, useRef, useState } from 'react'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'
import { useWarnBeforeUnload } from '@/hooks/useWarnBeforeUnload'

/** In a text field Escape belongs to the field. */
function isTextField(target: EventTarget | null): boolean {
  return hasOwnUndo(target) && !(target instanceof HTMLSelectElement)
}

interface EscapeSteps {
  /** Closes another dialog of the editor, if one is open. */
  cancelDialog?: (() => void) | null
  /** Ends what is going on in the editor. Tells whether there was anything. */
  stepBack?: () => boolean
}

export function useSegmentDismissal(
  isDirty: boolean,
  onClose: () => void,
  { cancelDialog, stepBack }: EscapeSteps = {},
) {
  // ── Discard-confirmation dialog ──────────────────────────────────────────
  const [discardDialogOpen, setDiscardDialogOpen] = useState(false)

  const handleClose = useCallback(() => {
    if (isDirty) {
      // Show the custom discard dialog instead of native window.confirm.
      setDiscardDialogOpen(true)
      return
    }
    onClose()
  }, [isDirty, onClose])

  useEffect(() => {
    // Each press does one thing, the first that applies.
    const h = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      if (discardDialogOpen) setDiscardDialogOpen(false)
      else if (cancelDialog) cancelDialog()
      else if (!isTextField(e.target) && !stepBack?.()) handleClose()
    }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [handleClose, discardDialogOpen, cancelDialog, stepBack])

  useWarnBeforeUnload(isDirty)

  // ── Body-scroll-lock (B2) ────────────────────────────────────────────────
  useEffect(() => {
    const prev = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.body.style.overflow = prev
    }
  }, [])

  // Focus-Trap
  const modalRootRef = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    const trap = (e: KeyboardEvent) => {
      if (e.key !== 'Tab') return
      const root = modalRootRef.current
      if (!root) return
      // `:disabled` also covers controls in a disabled fieldset, which have no attribute of their own.
      const focusable = Array.from(
        root.querySelectorAll<HTMLElement>('a[href], button, textarea, input, select, [tabindex]:not([tabindex="-1"])'),
      ).filter(el => !el.matches(':disabled'))
      if (focusable.length === 0) return
      const first = focusable[0]
      const last = focusable[focusable.length - 1]
      const active = document.activeElement as HTMLElement | null
      if (e.shiftKey && active === first) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && active === last) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', trap)
    return () => window.removeEventListener('keydown', trap)
  }, [])

  const cancelDiscard = useCallback(() => setDiscardDialogOpen(false), [])
  const confirmDiscard = useCallback(() => {
    setDiscardDialogOpen(false)
    onClose()
  }, [onClose])

  return { modalRootRef, handleClose, discardDialogOpen, cancelDiscard, confirmDiscard }
}
