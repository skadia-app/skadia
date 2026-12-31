import { cn } from '@/lib/utils'

/** The buttons in the header of the segment page; `active` marks a favorite or a running calculation. */
export function headerButtonClass(active = false, iconOnly = false) {
  return cn(
    'flex items-center gap-1.5 text-xs font-medium rounded-lg border transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
    iconOnly ? 'p-2.5' : 'px-3 py-1.5',
    active
      ? 'border-accent-DEFAULT/50 text-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
      : 'border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800',
  )
}
