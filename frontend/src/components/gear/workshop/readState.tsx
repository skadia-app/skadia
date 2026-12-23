import type { UseInfiniteQueryResult } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Spinner } from '@/components/ui/Spinner'
import { mutedClass, secondaryClass } from './controls'

/** Placeholder lines where the rows of a list will be. */
export function SkeletonRows({ rows }: { rows: number }) {
  return (
    <div aria-hidden="true" className="animate-pulse space-y-2 motion-reduce:animate-none">
      {Array.from({ length: rows }, (_, index) => (
        <div key={index} className="h-11 rounded-lg bg-neutral-100 dark:bg-neutral-900" />
      ))}
    </div>
  )
}

/** A list that is still being read; `rows` holds its place with that many placeholder lines. */
export function Loading({ text, rows, className = '' }: { text?: string; rows?: number; className?: string }) {
  const { t } = useTranslation()
  const status = (
    <p role="status" className={`flex items-center gap-2 ${mutedClass} ${rows ? '' : className}`}>
      <Spinner />
      {text ?? t('workshop.parts.loading')}
    </p>
  )
  if (!rows) return status
  return (
    <div className={`space-y-3 ${className}`}>
      {status}
      <SkeletonRows rows={rows} />
    </div>
  )
}

/** A list that could not be read, with the way to read it again. */
export function LoadFailed({
  onRetry,
  text,
  retryText,
  className = '',
}: {
  onRetry?: () => unknown
  text?: string
  retryText?: string
  className?: string
}) {
  const { t } = useTranslation()
  return (
    <div role="alert" className={`flex flex-wrap items-center gap-2 ${className}`}>
      <p className={mutedClass}>{text ?? t('workshop.history.route.loadFailed')}</p>
      {onRetry && (
        <button type="button" className={secondaryClass} onClick={() => void onRetry()}>
          {retryText ?? t('common.retry')}
        </button>
      )}
    </div>
  )
}

/** What a read says while it runs or after it failed; nothing once it is there. */
export function ReadState({
  pending,
  failed,
  rows,
  onRetry,
}: {
  pending: boolean
  failed: boolean
  /** Placeholder lines while the first page of a list is read. */
  rows?: number
  onRetry?: () => unknown
}) {
  if (failed) return <LoadFailed onRetry={onRetry} />
  return pending ? <Loading rows={rows} /> : null
}

type Pages = Pick<
  UseInfiniteQueryResult,
  'hasNextPage' | 'isError' | 'isFetchingNextPage' | 'fetchNextPage' | 'refetch'
>

/** The way to the next page of a list, or to read the list again after a page failed. */
export function LoadMore({ query }: { query: Pages }) {
  const { t } = useTranslation()
  if (query.isError) return <LoadFailed onRetry={query.refetch} />
  if (!query.hasNextPage) return null
  return (
    <button
      type="button"
      className={secondaryClass}
      disabled={query.isFetchingNextPage}
      onClick={() => void query.fetchNextPage()}
    >
      {query.isFetchingNextPage && <Spinner />}
      {t('workshop.parts.loadMore')}
    </button>
  )
}
