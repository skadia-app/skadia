import type { ReactNode } from 'react'
import { X } from 'lucide-react'

/** Room for the zoom control and the buttons beside it at the upper right edge. */
const WIDTH = {
  0: 'max-w-[calc(100%-4.25rem)]',
  1: 'max-w-[calc(100%-7rem)] max-[30rem]:max-w-[calc(100%-4.25rem)] max-[30rem]:top-14',
  3: 'max-w-[calc(100%-13rem)] max-[30rem]:max-w-[calc(100%-4.25rem)] max-[30rem]:top-14',
}

/**
 * The controls at the upper left edge of a map. They take several lines rather
 * than reach below the buttons on the right; on a phone they start below those.
 */
export function MapToolbar({
  buttons,
  children,
}: {
  /** How many buttons there can be beside the zoom control. */
  buttons: keyof typeof WIDTH
  children: ReactNode
}) {
  return (
    <div className={`absolute top-3 left-3 z-10 flex flex-wrap items-center gap-1.5 ${WIDTH[buttons]}`}>{children}</div>
  )
}

/** Closes a full-screen map, beside its zoom control. */
export function MapCloseButton({ title, onClose }: { title: string; onClose: () => void }) {
  return (
    <button
      type="button"
      onClick={onClose}
      title={title}
      className="absolute top-3 right-14 z-10 flex items-center justify-center w-9 h-9 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm text-neutral-700 dark:text-neutral-200 shadow-md cursor-pointer hover:bg-white dark:hover:bg-neutral-700 transition-colors"
    >
      <X className="w-4 h-4" aria-hidden="true" />
    </button>
  )
}
