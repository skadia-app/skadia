import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { cn } from '@/lib/utils'

export function Rows({ children, className }: { children: ReactNode; className?: string }) {
  return <ul className={cn('mt-2.5', className)}>{children}</ul>
}

/** A line that leads to what it is about. In three columns long titles are cut, so that all lines are equally high. */
export function Row({
  to,
  icon,
  title,
  detail,
  value,
}: {
  /** Without it the line leads nowhere. */
  to?: string
  icon?: ReactNode
  title: string
  detail?: string
  value?: ReactNode
}) {
  const line = 'flex min-h-12 items-center py-1.5 xl:py-0 gap-3.5 text-[15px]/5'
  const content = (
    <>
      {icon}
      <span className="min-w-0 flex-1 text-neutral-900 dark:text-neutral-100">
        <span className="line-clamp-2 wrap-anywhere group-hover:underline xl:line-clamp-1">{title}</span>
        {detail && (
          <span className="line-clamp-2 text-xs/4 xl:line-clamp-1 text-neutral-600 dark:text-neutral-400">
            {detail}
          </span>
        )}
      </span>
      {value && <span className="shrink-0 tabular-nums text-neutral-600 dark:text-neutral-400">{value}</span>}
    </>
  )
  return (
    <li className="border-t border-neutral-200 dark:border-neutral-800">
      {to ? (
        <Link
          to={to}
          title={title}
          className={cn(
            line,
            'group rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT',
          )}
        >
          {content}
        </Link>
      ) : (
        <div title={title} className={line}>
          {content}
        </div>
      )}
    </li>
  )
}
