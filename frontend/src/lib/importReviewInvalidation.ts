import type { QueryClient } from '@tanstack/react-query'

/** After entries of the import review list were added, answered or removed: the list and its counters. */
export function invalidateImportReview(qc: QueryClient): void {
  for (const key of ['import-queue', 'import-queue-count', 'import-queue-ignored-photos']) {
    qc.invalidateQueries({ queryKey: [key] })
  }
}
