import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'

const EDGE_PX = 16

interface RowMenuProps {
  /** What is chosen now. */
  label: ReactNode
  /** Name of the choice for screen readers. */
  title?: string
  open: boolean
  onOpenChange: (open: boolean) => void
  buttonRef?: React.Ref<HTMLButtonElement>
  children: ReactNode
}

/** A choice in the lowest row of the map that opens upwards. */
export function RowMenu({ label, title, open, onOpenChange, buttonRef, children }: RowMenuProps) {
  const listRef = useRef<HTMLDivElement>(null)
  const wrapperRef = useRef<HTMLDivElement>(null)
  const [shift, setShift] = useState(0)
  // A list that is wider than the room right of its button moves to the left.
  useLayoutEffect(() => {
    const list = listRef.current
    const map = list?.closest('[data-map-area]')
    if (!open || !list || !map) return
    const over = list.getBoundingClientRect().right + EDGE_PX - map.getBoundingClientRect().right
    setShift(previous => Math.max(0, previous + over))
  }, [open])
  useEffect(() => {
    if (!open) return
    const close = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented || document.querySelector('[aria-modal="true"]')) return
      event.preventDefault()
      onOpenChange(false)
    }
    document.addEventListener('keydown', close)
    return () => document.removeEventListener('keydown', close)
  }, [open, onOpenChange])
  // The chosen entry goes away with the list.
  useEffect(() => {
    const button = wrapperRef.current?.querySelector('button')
    if (!open || !button) return
    return () => {
      if (document.activeElement === document.body) button.focus({ preventScroll: true })
    }
  }, [open])
  return (
    <>
      {open && <div className="fixed inset-0 z-[9]" onClick={() => onOpenChange(false)} />}
      <div ref={wrapperRef} className="relative min-w-0">
        <button
          ref={buttonRef}
          type="button"
          aria-expanded={open}
          onClick={() => onOpenChange(!open)}
          className="flex max-w-full items-center gap-1.5 px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
        >
          {title && <span className="sr-only">{title}:</span>}
          {label}
          <svg
            aria-hidden
            className={`w-3 h-3 shrink-0 transition-transform ${open ? 'rotate-180' : ''}`}
            viewBox="0 0 20 20"
            fill="currentColor"
          >
            <path
              fillRule="evenodd"
              d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
              clipRule="evenodd"
            />
          </svg>
        </button>
        {open && (
          <div
            ref={listRef}
            style={{ left: -shift }}
            className="absolute bottom-full mb-1 flex flex-col rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/95 dark:bg-neutral-800/95 backdrop-blur-sm shadow-lg w-max min-w-full max-w-[min(16rem,var(--map-inner-width,100vw))] max-h-[max(0px,calc(var(--map-height,80dvh)-var(--map-controls-bottom,1rem)-var(--map-layer-row-height,2rem)-1rem))] overflow-y-auto z-10"
          >
            {children}
          </div>
        )}
      </div>
    </>
  )
}
