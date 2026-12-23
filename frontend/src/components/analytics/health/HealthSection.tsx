import type { ReactNode } from 'react'

interface Props {
  title: string
  subtitle?: string
  /** Beside the title, e.g. a badge. */
  titleExtra?: ReactNode
  /** Figures between title and chart, only shown with data. */
  summary?: ReactNode
  isLoading: boolean
  isError: boolean
  isEmpty: boolean
  /** Loading, error and empty text. */
  texts: { loading: string; loadFailed: string; noData: string }
  /** Height class shared by the chart and the text that replaces it. */
  height: string
  children: ReactNode
}

/** Frame of a chart on the health tab. Without data it is only one line high. */
export default function HealthSection({
  title,
  subtitle,
  titleExtra,
  summary,
  isLoading,
  isError,
  isEmpty,
  texts,
  height,
  children,
}: Props) {
  const heading = <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">{title}</h2>

  if (!isLoading && !isError && isEmpty) {
    return (
      <section className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 rounded-xl border border-dashed border-neutral-200 px-4 py-2.5 dark:border-neutral-800">
        {heading}
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{texts.noData}</p>
      </section>
    )
  }

  return (
    <section className="space-y-3">
      <div>
        <div className="flex flex-wrap items-center gap-2">
          {heading}
          {titleExtra}
        </div>
        {subtitle && <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{subtitle}</p>}
      </div>
      {!isLoading && !isError && summary}
      <div className="overflow-hidden rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900">
        {isLoading || isError ? (
          <div
            className={`flex items-center justify-center text-sm text-neutral-500 dark:text-neutral-400 ${height}`}
            role={isError ? 'alert' : 'status'}
          >
            {isError ? texts.loadFailed : texts.loading}
          </div>
        ) : (
          <div className={`w-full ${height}`}>{children}</div>
        )}
      </div>
    </section>
  )
}
