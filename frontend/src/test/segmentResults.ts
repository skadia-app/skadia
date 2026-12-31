import type { QueryClient } from '@tanstack/react-query'
import { expect } from 'vitest'
import { SEGMENT_RESULT_QUERY_KEYS } from '@/lib/valueCheckInvalidation'

/** Caches an answer under every key that shows times, places or counts of segments. */
export function cacheSegmentResults(client: QueryClient): void {
  for (const key of SEGMENT_RESULT_QUERY_KEYS) client.setQueryData([key, 'cached before'], {})
}

/** Expects all answers of `cacheSegmentResults` to load again when they are shown next. */
export function expectSegmentResultsOutdated(client: QueryClient): void {
  const fresh = SEGMENT_RESULT_QUERY_KEYS.filter(key => !client.getQueryState([key, 'cached before'])?.isInvalidated)
  expect(fresh).toEqual([])
}
