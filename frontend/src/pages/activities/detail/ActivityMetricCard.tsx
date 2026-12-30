import type { ReactNode } from 'react'

export function ActivityMetricCard({
  label,
  title,
  children,
  valueClass = 'text-neutral-900 dark:text-neutral-100',
}: {
  label: string
  title?: string
  children: ReactNode
  valueClass?: string
}) {
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
      <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{label}</div>
      <div className={`text-lg font-semibold ${valueClass}`} title={title}>
        {children}
      </div>
    </div>
  )
}
