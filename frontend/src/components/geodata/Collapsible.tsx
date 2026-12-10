import { useId, useState, type ReactNode } from 'react'
import { ChevronDown, ChevronRight } from 'lucide-react'

interface CollapsibleProps {
  title: string
  /** Shown after the title, e.g. a count. */
  badge?: ReactNode
  /** Controls the state from outside; without it the section opens and closes on its own, closed at first. */
  open?: boolean
  onOpenChange?: (open: boolean) => void
  contentClassName?: string
  /** Rendered only while the section is open. */
  children: ReactNode
}

/** Collapsible section of the Daten tab. */
export default function Collapsible({
  title,
  badge,
  open: controlledOpen,
  onOpenChange,
  contentClassName = 'space-y-3 px-4 pb-4',
  children,
}: CollapsibleProps) {
  const [innerOpen, setInnerOpen] = useState(false)
  const contentId = useId()
  const open = controlledOpen ?? innerOpen
  return (
    <section className="rounded-xl border border-neutral-200 dark:border-neutral-800">
      <button
        type="button"
        className="flex w-full items-center gap-1.5 px-4 py-3 text-left text-sm font-medium text-neutral-800 dark:text-neutral-200 cursor-pointer"
        aria-expanded={open}
        aria-controls={contentId}
        onClick={() => {
          setInnerOpen(!open)
          onOpenChange?.(!open)
        }}
      >
        {open ? <ChevronDown size={15} aria-hidden="true" /> : <ChevronRight size={15} aria-hidden="true" />}
        {title}
        {badge}
      </button>
      <div id={contentId} hidden={!open} className={contentClassName}>
        {open && children}
      </div>
    </section>
  )
}
