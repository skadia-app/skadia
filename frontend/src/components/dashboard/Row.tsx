import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'

export function Rows({ children }: { children: ReactNode }) {
  return <ul className="mt-2.5">{children}</ul>
}

/** A line that leads to what it is about. In three columns long titles are cut, so that all lines are equally high. */
export function Row({
  to,
  icon,
  title,
  detail,
  value,
}: {
  to: string
  icon?: ReactNode
  title: string
  detail?: string
  value?: ReactNode
}) {
  return (
    <li className="border-t border-neutral-200 dark:border-neutral-800">
      <Link
        to={to}
        title={title}
        className="group flex min-h-12 items-center py-1.5 xl:py-0 gap-3.5 rounded text-[15px]/5 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT"
      >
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
      </Link>
    </li>
  )
}
