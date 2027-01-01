import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import type { Tag } from '@/api/tags'
import { UnlocatedActivityList } from '@/components/UnlocatedActivityList'
import type { useAssignToLocationTag } from '@/hooks/useAssignToLocationTag'
import { useUnlocatedActivities } from '@/hooks/useUnlocatedActivities'

interface Props {
  tag: Tag
  assignment: ReturnType<typeof useAssignToLocationTag>
  onBack: () => void
  onClose: () => void
}

/** View of the location tag dialog that assigns activities without GPS to the tag. */
export function AddUnlocatedActivities({ tag, assignment, onBack, onClose }: Props) {
  const { t } = useTranslation()
  const list = useUnlocatedActivities()
  const { assign, isPending, error } = assignment
  const count = list.selectedIds.size

  const heading = useRef<HTMLHeadingElement>(null)
  useEffect(() => heading.current?.focus(), [])

  return (
    <div className="flex flex-col max-h-[85vh] overflow-y-auto">
      <div className="px-4 py-3 flex items-start justify-between gap-3 flex-shrink-0 border-b border-neutral-100 dark:border-neutral-800">
        <div className="min-w-0">
          <h2 ref={heading} tabIndex={-1} className="text-sm font-semibold outline-none">
            {t('indoorAssign.addWithoutGps')}
          </h2>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 [overflow-wrap:anywhere]">{tag.name}</p>
        </div>
        <button
          type="button"
          aria-label={t('common.close')}
          onClick={onClose}
          disabled={isPending}
          className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      <UnlocatedActivityList list={list} disabled={isPending} />

      <div className="px-4 py-3 space-y-2 flex-shrink-0 border-t border-neutral-100 dark:border-neutral-800">
        {error && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {t('indoorAssign.assignFailed')}
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2">
          <button
            type="button"
            onClick={onBack}
            disabled={isPending}
            className="px-3 py-1.5 rounded-lg text-sm border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('common.back')}
          </button>
          <button
            type="button"
            onClick={() => assign({ tagId: tag.id, activityIds: Array.from(list.selectedIds) }, onBack)}
            disabled={isPending || count === 0}
            className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {isPending
              ? t('indoorAssign.assigning')
              : count === 0
                ? t('indoorAssign.assign')
                : t('indoorAssign.assignSelected', { count })}
          </button>
        </div>
      </div>
    </div>
  )
}
