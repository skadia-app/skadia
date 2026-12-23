import { useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { useMediaQuery } from '@/hooks/useMediaQuery'

/** The variant `compact` of the stylesheet: the details cover the map. */
export const COMPACT_QUERY = '(width < 48rem) or (height < 30rem)'

/** Opens and closes the details of the segment where they have no place beside the map. */
export function useDetailsSheet() {
  const compact = useMediaQuery(COMPACT_QUERY)
  const [open, setOpen] = useState(false)
  const detailsRef = useRef<HTMLElement | null>(null)
  const detailsButtonRef = useRef<HTMLButtonElement | null>(null)

  /** Focuses the details, or one field of them. */
  const openDetails = (field?: string) => {
    // Visible before it gets the focus, and in the same event: otherwise a phone shows no keyboard.
    flushSync(() => setOpen(compact))
    const details = detailsRef.current
    ;((field && details?.querySelector<HTMLElement>(field)) || details)?.focus()
  }
  const closeDetails = () => {
    setOpen(false)
    detailsButtonRef.current?.focus()
  }

  // Open details are open again when the phone is turned back.
  const sheetOpen = compact && open
  const toggleDetails = () => (sheetOpen ? closeDetails() : openDetails())

  return { sheetOpen, openDetails, closeDetails, toggleDetails, detailsRef, detailsButtonRef }
}
