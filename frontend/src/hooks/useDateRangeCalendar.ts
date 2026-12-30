import { useEffect, useEffectEvent, useRef, useState, type RefObject } from 'react'
import type { PropsRangeRequired } from 'react-day-picker'
import { useClickOutside } from '@/hooks/useClickOutside'
import { parseLocalISO, toLocalISO } from '@/lib/dateUtils'

export interface DateRangeCalendarOptions {
  dateFrom: string
  dateTo: string
  onChange: (from: string, to: string) => void
  /** Open the popover on first render. Useful when the picker is revealed
   *  by a parent's toggle and the trigger button would force a redundant click. */
  defaultOpen?: boolean
  /** The caller's own button, instead of the one of the picker — only the popover renders.
   *  Caller is responsible for mounting/unmounting the component to control visibility,
   *  also when the button is clicked again. */
  openerRef?: RefObject<HTMLButtonElement | null>
  /** Called when the popover closes (outside click, Escape, close button, range completion).
   *  Lets a parent dismiss the wrapper. */
  onClose?: () => void
}

export function useDateRangeCalendar({
  dateFrom,
  dateTo,
  onChange,
  defaultOpen,
  openerRef,
  onClose,
}: DateRangeCalendarOptions) {
  const [open, setOpen] = useState(defaultOpen ?? false)
  // The first day of a new range. The range is passed on when it is complete.
  const [start, setStart] = useState<Date>()
  const ref = useRef<HTMLDivElement>(null)
  const ownTriggerRef = useRef<HTMLButtonElement>(null)
  const triggerRef = openerRef ?? ownTriggerRef

  function close() {
    setOpen(false)
    setStart(undefined)
    onClose?.()
  }

  /** Closing removes the focused element of the popover: the focus goes back to the button. */
  function closeToTrigger() {
    close()
    triggerRef.current?.focus()
  }

  useClickOutside(
    ref,
    e => {
      if (!openerRef?.current?.contains(e.target as Node)) close()
    },
    open,
  )

  // Before the dialog around it hears of the key. Changing the month can drop
  // the focus out of the popover, so listening there would miss it.
  const closeOnEscape = useEffectEvent((e: KeyboardEvent) => {
    if (e.key !== 'Escape') return
    e.stopPropagation()
    closeToTrigger()
  })
  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => closeOnEscape(e)
    document.addEventListener('keydown', onKeyDown, true)
    return () => document.removeEventListener('keydown', onKeyDown, true)
  }, [open])

  const selection: PropsRangeRequired = {
    mode: 'range',
    // A day begins a new range and the next one ends it, also the same day again.
    resetOnSelect: true,
    // Without it, a click on a single day that is already set clears the period.
    required: true,
    selected: {
      from: start ?? (dateFrom ? parseLocalISO(dateFrom) : undefined),
      to: !start && dateTo ? parseLocalISO(dateTo) : undefined,
    },
    onSelect({ from, to }) {
      if (!from || !to) {
        setStart(from)
        return
      }
      onChange(toLocalISO(from), toLocalISO(to))
      closeToTrigger()
    },
  }

  function reset() {
    setStart(undefined)
    onChange('', '')
    triggerRef.current?.focus()
  }

  return {
    ref,
    triggerRef,
    open,
    toggle: () => (open ? close() : setOpen(true)),
    close,
    closeToTrigger,
    reset,
    selection,
  }
}
