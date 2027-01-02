import { cn } from '@/lib/utils'

/** What a chosen point stands for, above it; `edge` is how close its middle may come to the sides. */
export function PointLabel({
  text,
  x,
  y,
  edge = '5rem',
}: {
  text: string
  x: number | string
  y: number | string
  edge?: string
}) {
  return (
    <div
      aria-hidden="true"
      className={cn(
        'pointer-events-none absolute z-10 -translate-x-1/2 -translate-y-[calc(100%+12px)] whitespace-nowrap rounded-lg px-2.5 py-1 text-xs font-medium tabular-nums',
        'bg-neutral-900 text-white dark:bg-neutral-100 dark:text-neutral-900',
      )}
      style={{ left: `clamp(${edge}, ${typeof x === 'number' ? `${x}px` : x}, calc(100% - ${edge}))`, top: y }}
    >
      {text}
    </div>
  )
}

export const SLIDER_CLASS =
  'absolute inset-x-0 bottom-0 cursor-crosshair focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT'
export const POINT_CLASS = 'fill-accent-DEFAULT stroke-white dark:stroke-neutral-950'
