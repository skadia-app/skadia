import { useEffect, useRef } from 'react'

// Selectors for all natively focusable elements
const FOCUSABLE = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(', ')

/**
 * Focus and keys of a modal dialog: the focus moves into the panel, stays there
 * and returns to where it was; Escape closes. The panel needs `tabIndex={-1}`,
 * and the dialog element takes `handleFocus` as its `onFocus`.
 */
export function useDialogFocus(onClose: () => void) {
  const panelRef = useRef<HTMLDivElement>(null)
  // Save the element that had focus before the modal opened
  const returnFocusRef = useRef<Element | null>(null)

  // The page behind the modal takes no focus. A menu that opened the modal gives it back to its button only once the
  // modal is there; Esc would then not reach the modal, and typing would act on the page.
  // Declared first, so it has ended when closing returns the focus.
  const ownFocus = useRef<Event>(null)
  useEffect(() => {
    const panel = panelRef.current
    if (!panel) return
    let last: Element | null = null
    // An open menu that keeps the focus itself takes it back at once; it lets go when it closes.
    let reclaiming = false
    const onFocusIn = (e: FocusEvent) => {
      if (reclaiming || !(e.target instanceof Element)) return
      if (panel.contains(e.target)) last = e.target
      // React reports the focus of content the modal shows elsewhere in the page as its own; other dialogs keep theirs.
      else if (ownFocus.current !== e && !e.target.closest('[role=dialog],[role=alertdialog]')) {
        reclaiming = true
        ;(last instanceof HTMLElement && last.isConnected ? last : panel).focus()
        reclaiming = false
      }
    }
    document.addEventListener('focusin', onFocusIn)
    return () => document.removeEventListener('focusin', onFocusIn)
  }, [])

  useEffect(() => {
    // Capture the trigger element before we move focus away
    returnFocusRef.current = document.activeElement

    // Focus the first focusable element inside the modal (or the panel itself)
    const panel = panelRef.current
    if (panel) {
      const first = panel.querySelector<HTMLElement>(FOCUSABLE)
      if (first) {
        first.focus()
      } else {
        panel.focus()
      }
    }

    return () => {
      // Return focus to the element that triggered the modal
      const target = returnFocusRef.current
      if (target instanceof HTMLElement) {
        target.focus()
      }
    }
  }, [])

  // An action that becomes unavailable while it has the focus (disabled, or
  // removed on a content change) drops the focus to the page. The panel's key
  // handling (Esc, Tab trap) would then no longer apply, and Tab would move
  // through the page behind the modal: take the focus back into the panel.
  useEffect(() => {
    const panel = panelRef.current
    if (!panel) return
    // Whether the focus was last inside this panel; a modal opened on top
    // takes it away, and this panel then leaves it alone.
    let focusInside = panel.contains(document.activeElement)
    const onFocusIn = () => {
      focusInside = true
    }
    const onFocusOut = (e: FocusEvent) => {
      const next = e.relatedTarget
      if (next instanceof Node && !panel.contains(next)) focusInside = false
    }
    const reclaim = () => {
      if (!focusInside) return
      const active = document.activeElement
      const lost =
        active === null ||
        active === document.body ||
        (active instanceof HTMLElement && panel.contains(active) && active.matches(':disabled'))
      if (lost) panel.focus()
    }
    panel.addEventListener('focusin', onFocusIn)
    panel.addEventListener('focusout', onFocusOut)
    const observer = new MutationObserver(reclaim)
    observer.observe(panel, { subtree: true, childList: true, attributes: true, attributeFilter: ['disabled'] })
    return () => {
      observer.disconnect()
      panel.removeEventListener('focusin', onFocusIn)
      panel.removeEventListener('focusout', onFocusOut)
    }
  }, [])

  function handleFocus(e: React.FocusEvent) {
    ownFocus.current = e.nativeEvent
  }

  function handleKeyDown(e: React.KeyboardEvent<HTMLDivElement>) {
    if (e.key === 'Escape') {
      e.stopPropagation()
      onClose()
      return
    }

    if (e.key !== 'Tab') return

    const panel = panelRef.current
    if (!panel) return

    const focusable = Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE))
    if (focusable.length === 0) {
      // Nothing to move to: keep the focus on the panel.
      e.preventDefault()
      return
    }

    const first = focusable[0]
    const last = focusable[focusable.length - 1]

    if (document.activeElement === panel) {
      // The panel itself (after an action went away): continue inside.
      e.preventDefault()
      ;(e.shiftKey ? last : first).focus()
      return
    }

    if (e.shiftKey) {
      // Shift+Tab at first element → wrap to last
      if (document.activeElement === first) {
        e.preventDefault()
        last.focus()
      }
    } else {
      // Tab at last element → wrap to first
      if (document.activeElement === last) {
        e.preventDefault()
        first.focus()
      }
    }
  }

  return { panelRef, handleKeyDown, handleFocus }
}
