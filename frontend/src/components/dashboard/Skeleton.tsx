import { cn } from '@/lib/utils'

/** Keeps the place of a part that is loading. */
export function Skeleton({ className }: { className?: string }) {
  return (
    <div
      aria-hidden="true"
      className={cn('rounded-2xl bg-neutral-100 motion-safe:animate-pulse dark:bg-neutral-900', className)}
    />
  )
}
