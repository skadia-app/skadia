import { memo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { GroupOverview } from '@/api/recordingGroups'
import DissolveGroupDialog from '@/components/DissolveGroupDialog'
import { RecordingCard, secondaryButton } from '@/components/fusion/RecordingCard'
import SportConflictBanner, { groupSportChoices } from '@/components/fusion/SportConflictBanner'

const GroupItem = memo(function GroupItem({ group, unavailable }: { group: GroupOverview; unavailable?: string }) {
  const navigate = useNavigate()
  const { t } = useTranslation()
  const [showDissolveDialog, setShowDissolveDialog] = useState(false)
  const [dissolved, setDissolved] = useState(false)
  const [selectedSport, setSelectedSport] = useState<string | null>(null)
  if (dissolved) return null

  const choices = groupSportChoices(group.recordings)
  const selected = choices.find(choice => choice.key === selectedSport)
  const needsSport = choices.length > 1 && !selected

  function openEditor() {
    const params = new URLSearchParams({ group: group.id })
    if (selected) {
      params.set('sport_type', selected.sportType)
      if (selected.subType) params.set('sub_type', selected.subType)
      params.set('is_electric', String(!!selected.isElectric))
      params.set('is_indoor', String(!!selected.isIndoor))
      params.set('is_virtual', String(!!selected.isVirtual))
    }
    navigate(`/fusion?${params.toString()}`)
  }

  return (
    <>
      <RecordingCard value={group}>
        {choices.length > 1 && (
          <SportConflictBanner
            choices={choices}
            selectedKey={selectedSport}
            onSelect={choice => setSelectedSport(choice.key)}
          />
        )}
        <div className="flex flex-wrap gap-2">
          <button type="button" onClick={() => navigate(`/activities/group/${group.id}`)} className={secondaryButton}>
            {t('workshopOperations.duplicateReview.viewGroup')}
          </button>
          <button
            type="button"
            onClick={openEditor}
            disabled={needsSport || !!unavailable}
            title={needsSport ? t('workshopOperations.duplicateReview.chooseSportFirstTitle') : undefined}
            className={secondaryButton}
          >
            {t('workshopOperations.fusionQueue.merge')}
          </button>
          <button
            type="button"
            disabled={!!unavailable}
            onClick={() => setShowDissolveDialog(true)}
            className={secondaryButton}
          >
            {t('workshopOperations.recordingGroup.dissolveGroup')}
          </button>
        </div>
        {needsSport && (
          <p className="mt-2 text-sm text-amber-800 dark:text-amber-300">
            {t('workshopOperations.duplicateReview.chooseSportHint')}
          </p>
        )}
      </RecordingCard>
      {showDissolveDialog && (
        <DissolveGroupDialog
          group={group}
          unavailable={unavailable}
          onDissolved={() => setDissolved(true)}
          onClose={() => setShowDissolveDialog(false)}
        />
      )}
    </>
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
