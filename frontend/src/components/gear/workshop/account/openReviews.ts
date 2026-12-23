import type { WorkshopView } from '@/api/workshop'
import { useGearDuplicates } from '@/components/gear/merge/useGearDuplicates'

/** How many cases the page for checking assignments lists: what the workshop could not settle, and possible duplicates. */
export function useOpenReviews({ counts, anchorIssues, restoreNotices }: WorkshopView) {
  const { pairs } = useGearDuplicates()
  return (
    (counts.reviews ?? 0) +
    (counts.proposals ?? 0) +
    (counts.conflicts ?? 0) +
    (counts.legacyConflicts ?? 0) +
    (anchorIssues?.length ?? 0) +
    (restoreNotices?.length ?? 0) +
    pairs.length
  )
}
