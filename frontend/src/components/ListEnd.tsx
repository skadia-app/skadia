import type { UseInfiniteQueryResult } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { LoadFailed } from '@/components/gear/workshop/readState'
import { useLoadRetry } from '@/hooks/useInfiniteScroll'
import { cn } from '@/lib/utils'

interface Props {
  query: Pick<
    UseInfiniteQueryResult,
    | 'hasNextPage'
    | 'isFetching'
    | 'isFetchingNextPage'
    | 'fetchNextPage'
    | 'isError'
    | 'isFetchNextPageError'
    | 'refetch'
  >
  /** Says which list could not be loaded. */
  failedText: string
  /** The button that reads the next page. */
  moreText: string
  buttonClass: string
  className?: string
}

/**
 * The end of a list that reads its next page with a button. Below the rows, or
 * in their place while there are none, it reports a failure and offers to try again.
 * Reading the next page would discard a running refresh, so the button waits for it.
 */
export function ListEnd({ query, failedText, moreText, buttonClass, className }: Props) {
  const { t } = useTranslation()
  const { retryLoad, isLoadingMore } = useLoadRetry(query)
  const failed = query.isError && !query.isFetching
  return (
    <div className="relative">
      {/* Always there, because screen readers announce only changes inside an existing status. */}
      <p role="status" className="sr-only">
        {isLoadingMore && t('common.loading')}
      </p>
      {failed && <LoadFailed onRetry={retryLoad} text={failedText} className={className} />}
      {!failed && (query.hasNextPage || isLoadingMore) && (
        <div className={cn('flex', className)}>
          <button
            type="button"
            onClick={() => void query.fetchNextPage({ cancelRefetch: false })}
            disabled={isLoadingMore}
            className={buttonClass}
          >
            {isLoadingMore ? t('common.loading') : moreText}
          </button>
        </div>
      )}
    </div>
  )
}
