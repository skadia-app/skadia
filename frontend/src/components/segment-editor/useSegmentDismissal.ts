import { useCallback, useEffect, useRef, useState } from 'react'

export function useSegmentDismissal(isDirty: boolean, onClose: () => void) {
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
    const h = (e: KeyboardEvent) => {
      if (e.key === 'Escape') handleClose()
    }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [handleClose])

  useEffect(() => {
    if (!isDirty) return
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [isDirty])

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
      const focusable = root.querySelectorAll<HTMLElement>(
        'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])',
      )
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
