import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'

export function Rows({ children }: { children: ReactNode }) {
  return <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">{children}</ul>
}

/** A line that leads to what it is about, with its value or else the word for going there. */
export function Row({ to, title, detail, value }: { to: string; title: string; detail?: string; value?: string }) {
  const { t } = useTranslation()
  return (
    <li>
      <Link
        to={to}
        className="group flex items-baseline justify-between gap-4 rounded py-3 text-[15px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
      >
        <span className="min-w-0 wrap-anywhere text-neutral-900 dark:text-neutral-100">
          <span className="group-hover:underline">{title}</span>
          {detail && <span className="block text-sm text-neutral-600 dark:text-neutral-400">{detail}</span>}
        </span>
        {value === undefined ? (
          <span className="shrink-0 font-medium text-accent-600 dark:text-accent-400">
            {t('workshop.home.openNotice')}
          </span>
        ) : (
          <span className="shrink-0 font-semibold tabular-nums text-neutral-900 dark:text-neutral-100">{value}</span>
        )}
      </Link>
    </li>
  )
}
