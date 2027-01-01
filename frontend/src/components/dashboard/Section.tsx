import { useId, type ReactNode } from 'react'

/** A part of the dashboard under its heading. */
export function Section({
  title,
  action,
  className,
  children,
}: {
  title: string
  action?: ReactNode
  className?: string
  children: ReactNode
}) {
  const id = useId()
  return (
    <section aria-labelledby={id} className={className}>
      <div className="mb-4 flex items-baseline justify-between gap-4">
        <h2 id={id} className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {title}
        </h2>
        {action}
      </div>
      {children}
    </section>
  )
}
