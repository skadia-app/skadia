import { useCallback, useEffect, useState } from 'react'
import type { UseInfiniteQueryResult } from '@tanstack/react-query'

type Pages = Pick<
  UseInfiniteQueryResult,
  | 'hasNextPage'
  | 'isFetching'
  | 'isFetchingNextPage'
  | 'fetchNextPage'
  | 'isError'
  | 'isFetchNextPageError'
  | 'refetch'
  | 'dataUpdatedAt'
>

interface Options {
  enabled?: boolean
  /** How far ahead of the end of the list the next page is read, as an IntersectionObserver margin. */
  rootMargin: string
}

/** What every list read page by page needs, also one that loads on with a button. */
export function useLoadRetry(query: Omit<Pages, 'dataUpdatedAt'>) {
  const { hasNextPage, isFetching, isFetchingNextPage, fetchNextPage, isError, isFetchNextPageError, refetch } = query

  /** Reads again what failed: the next page, or else the pages already shown. */
  const retryLoad = useCallback(() => {
    if (isFetchNextPageError) void fetchNextPage()
    else void refetch()
  }, [isFetchNextPageError, fetchNextPage, refetch])

  return {
    retryLoad,
    /**
     * The next page is being read, or the whole list again after a failure. A refresh also
     * counts while there is more to read, because the next page waits for it.
     */
    isLoadingMore: isFetchingNextPage || (isFetching && (isError || hasNextPage)),
  }
}

/**
 * Reads the next page of a list when its end comes into view. After a failure
 * it stops until `retryLoad` was called. Put `sentinelRef` on an element at the
 * end of the list; it may come and go with the rows.
 */
export function useInfiniteScroll(query: Pages, { enabled = true, rootMargin }: Options) {
  const { hasNextPage, isFetching, fetchNextPage, isError, dataUpdatedAt } = query
  const { retryLoad, isLoadingMore } = useLoadRetry(query)
  const [sentinel, sentinelRef] = useState<HTMLElement | null>(null)

  useEffect(() => {
    // A new observer reports a visible end of the list at once. After a failure
    // that would ask again without end, so only the retry button goes on.
    if (!enabled || isError || !sentinel) return
    const observer = new IntersectionObserver(
      entries => {
        // Several changes can arrive at once, the newest last.
        if (!entries.at(-1)?.isIntersecting || !hasNextPage || isFetching) return
        // A refresh that has just begun goes on. When it is done, a new
        // observer reports the end again.
        void fetchNextPage({ cancelRefetch: false })
      },
      { rootMargin },
    )
    observer.observe(sentinel)
    return () => observer.disconnect()
    // An answer can arrive before isFetching was ever rendered as true. Only
    // dataUpdatedAt tells then that the end has to be looked at again.
  }, [enabled, rootMargin, sentinel, isError, hasNextPage, isFetching, fetchNextPage, dataUpdatedAt])

  return {
    sentinelRef,
    retryLoad,
    isLoadingMore,
  }
}
