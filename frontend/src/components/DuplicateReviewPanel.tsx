import { memo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fusableRecordings } from '@/lib/fusableRecordings'
import type { GroupOverview } from '@/api/recordingGroups'
import RecordingGroupActions from '@/components/DissolveGroupDialog'
import { RecordingCard, secondaryButton } from '@/components/fusion/RecordingCard'
import { GroupSportQuestion, useGroupSport } from '@/components/fusion/RecordingGroupSport'

const GroupItem = memo(function GroupItem({ group, unavailable }: { group: GroupOverview; unavailable?: string }) {
  const navigate = useNavigate()
  const { t } = useTranslation()
  const [dissolved, setDissolved] = useState(false)
  const sport = useGroupSport(group.id, group.sport_question)
  if (dissolved) return null
  const canFuse = fusableRecordings(group.recordings).length > 0

  return (
    <RecordingCard value={group}>
      <GroupSportQuestion state={sport} disabled={!!unavailable} />
      {!canFuse && (
        <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshopOperations.fusion.tooFewSources')}</p>
      )}
      <div className="mt-3 flex flex-wrap gap-2">
        <button
          ref={sport.focusFallback}
          type="button"
          disabled={sport.saving}
          onClick={() => navigate(`/activities/group/${group.id}`)}
          className={secondaryButton}
        >
          {t('workshopOperations.duplicateReview.viewGroup')}
        </button>
        {canFuse && (
          <button
            type="button"
            onClick={() => navigate(sport.editorUrl())}
            disabled={!!unavailable || sport.saving}
            className={secondaryButton}
          >
            {t('workshopOperations.fusionQueue.merge')}
          </button>
        )}
        <RecordingGroupActions
          group={group}
          unavailable={unavailable}
          disabled={sport.saving}
          onDissolved={() => setDissolved(true)}
          className={secondaryButton}
        />
      </div>
    </RecordingCard>
  )
})

export default function DuplicateReviewPanel({
  groups,
  unavailable,
}: {
  groups: GroupOverview[]
  unavailable?: string
}) {
  const { t } = useTranslation()
  if (!groups.length && unavailable) return null
  if (!groups.length)
    return (
      <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshopOperations.duplicateReview.empty')}</p>
    )
  return groups.map(group => <GroupItem key={group.id} group={group} unavailable={unavailable} />)
}
