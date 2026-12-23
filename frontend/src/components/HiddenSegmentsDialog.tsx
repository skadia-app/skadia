import { useId } from 'react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { SegmentRef } from '@/api/segments'
import { ModalShell } from '@/components/ui/ModalShell'

/** Names the segments that a saved private zone has just made private. */
export function HiddenSegmentsDialog({ segments, onClose }: { segments: SegmentRef[]; onClose: () => void }) {
  const { t } = useTranslation()
  const titleId = useId()

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-md"
      className="mx-3 flex max-h-[90dvh] w-full flex-col"
      ariaLabelledBy={titleId}
    >
      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {t('privacyZones.hiddenSegments.title', { count: segments.length })}
      </h2>
      <p className="mt-2 text-sm text-neutral-600 dark:text-neutral-400">
        {t('privacyZones.hiddenSegments.message', { count: segments.length })}
      </p>
      <ul className="mt-4 min-h-0 overflow-y-auto rounded-lg border border-neutral-200 dark:border-neutral-800 divide-y divide-neutral-200 dark:divide-neutral-800">
        {segments.map(segment => (
          <li key={segment.id}>
            <Link
              to={`/segments/${segment.id}`}
              className="block px-3 py-2 text-sm text-accent-DEFAULT hover:bg-neutral-50 dark:hover:bg-neutral-800 break-words transition-colors"
            >
              {segment.name}
            </Link>
          </li>
        ))}
      </ul>
      <div className="mt-4 flex flex-wrap justify-end gap-2">
        <Link
          to="/segments?zone_hidden=true"
          className="rounded-lg border border-neutral-200 dark:border-neutral-700 px-4 py-2 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors"
        >
          {t('privacyZones.hiddenSegments.showInList')}
        </Link>
        <button
          type="button"
          onClick={onClose}
          className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 transition-colors"
        >
          {t('common.close')}
        </button>
      </div>
    </ModalShell>
  )
}
