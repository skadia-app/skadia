import type { ReactNode } from 'react'

/** Explains a layer below its line in the list. `fixed` when the text never changes and needs no announcement. */
export function LayerNote({ children, fixed = false }: { children: ReactNode; fixed?: boolean }) {
  return (
    <div role={fixed ? undefined : 'status'} className="ml-11 mr-1 text-[11px] text-neutral-500 dark:text-neutral-400">
      {children}
    </div>
  )
}
