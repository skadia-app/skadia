import { Link } from 'react-router-dom'
import type { RecordingGroup } from '@/api/types'
import { getSourceColor } from '@/lib/comparisonColors'
import { useTranslation } from 'react-i18next'
import { canonicalUuid } from '@/lib/uuid'
import { recordingLabels } from '@/lib/recordingLabels'

interface ActivitySourceTabsProps {
  recordingGroup?: RecordingGroup | null
  labels?: ReadonlyMap<string, string>
  activeActivityId?: string
  onActiveActivityChange?: (activityId: string) => void
}

export default function ActivitySourceTabs({
  recordingGroup,
  labels,
  activeActivityId,
  onActiveActivityChange,
}: ActivitySourceTabsProps) {
  const { t } = useTranslation()
  if (!recordingGroup || recordingGroup.members.length <= 1) return null

  const names = labels ?? recordingLabels(t, recordingGroup.members)
  return (
    <div className="flex min-w-0 items-center gap-4 overflow-x-auto border-b border-neutral-200 pb-px dark:border-neutral-800">
      {recordingGroup.members.map((member, i) => {
        const id = canonicalUuid(member.activity_id)
        const active = id === canonicalUuid(activeActivityId ?? '')
        const label = names.get(id) ?? t('common.unknown')
        return (
          <button
            key={member.activity_id}
            type="button"
            aria-current={active ? 'page' : undefined}
            onClick={() => onActiveActivityChange?.(member.activity_id)}
            className={`shrink-0 border-b-2 px-1 py-2 text-sm transition-colors ${
              active
                ? 'border-accent-DEFAULT text-accent-DEFAULT font-medium'
                : 'border-transparent text-neutral-500 dark:text-neutral-400 hover:text-neutral-800 dark:hover:text-neutral-200'
            }`}
          >
            <span
              className="mr-2 inline-block h-2 w-2 rounded-full align-middle"
              style={{ background: getSourceColor(i) }}
            />
            {label}
          </button>
        )
      })}
      <Link
        to={`/activities/group/${recordingGroup.id}`}
        className="ml-auto shrink-0 text-xs text-accent-DEFAULT hover:underline"
      >
        {t('activityDetail.overview.compare')} →
      </Link>
    </div>
  )
}
