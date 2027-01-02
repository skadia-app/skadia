import { useId, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { cn } from '@/lib/utils'

/** A part of the dashboard under its heading. With `to`, all of it leads there. */
export function Section({
  title,
  to,
  action,
  center = false,
  className,
  children,
}: {
  title: string
  to?: string
  action?: ReactNode
  /** For an action higher than a line. */
  center?: boolean
  className?: string
  children?: ReactNode
}) {
  const id = useId()
  return (
    <section aria-labelledby={id} className={cn('relative min-w-0', className)}>
      <div
        className={cn(
          'flex justify-between gap-4 text-[15px]/6 text-neutral-600 dark:text-neutral-400',
          center ? 'items-center' : 'items-baseline',
        )}
      >
        <h2 id={id} className="text-[17px]/6 font-semibold text-neutral-900 dark:text-neutral-100">
          {to ? (
            <Link
              to={to}
              className="after:absolute after:inset-0 after:rounded-lg hover:underline focus-visible:outline-none focus-visible:after:ring-2 focus-visible:after:ring-accent-DEFAULT"
            >
              {title}
            </Link>
          ) : (
            title
          )}
        </h2>
        {action}
      </div>
      {children}
    </section>
  )
}

/** The link or button next to a heading. */
export const ACTION_CLASS =
  'shrink-0 cursor-pointer rounded hover:text-neutral-900 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:hover:text-neutral-100'
