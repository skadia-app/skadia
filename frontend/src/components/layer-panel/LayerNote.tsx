import type { ReactNode } from 'react'

/** Explains a layer below its line in the list. */
export function LayerNote({ children }: { children: ReactNode }) {
  return (
    <div role="status" className="ml-11 mr-1 text-[11px] text-neutral-500 dark:text-neutral-400">
      {children}
    </div>
  )
}
