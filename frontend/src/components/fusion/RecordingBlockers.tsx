import { Trans, useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { RecordingCase } from '@/api/importWizard'
import type { RecordingPreview } from '@/api/recordingGroups'
import { displayActivityTitle } from '@/lib/activityTitle'

const messageKey = {
  multisport_leg: ['recordingCards.blockedLeg', 'recordingCards.blockedLegUnknown'],
  fusion_source: ['recordingCards.blockedSource', 'recordingCards.blockedSourceUnknown'],
} as const

export function groupBlockersByRecording(
  recordings: RecordingPreview[],
  blockers: RecordingCase['blockers'] | null | undefined,
) {
  const ids = new Set(recordings.map(recording => recording.id))
  const grouped = new Map<string, RecordingCase['blockers']>()
  for (const blocker of blockers ?? []) {
    if (!ids.has(blocker.recording_id) || !messageKey[blocker.reason]) continue
    const group = grouped.get(blocker.recording_id)
    if (group) group.push(blocker)
    else grouped.set(blocker.recording_id, [blocker])
  }
  return grouped
}

export function RecordingBlockers({
  recording,
  blockers,
}: {
  recording: RecordingPreview
  blockers: RecordingCase['blockers']
}) {
  const { t } = useTranslation()
  const title = (activity: Parameters<typeof displayActivityTitle>[0]) =>
    displayActivityTitle(activity, t('common.untitled'))
  const messages = blockers.map(({ reason, activity }) => {
    const keys = messageKey[reason]
    return (
      <p key={reason + ':' + activity?.id}>
        <Trans
          i18nKey={keys[activity ? 0 : 1]}
          components={{
            recording: <strong>{title(recording)}</strong>,
            target: activity ? (
              <Link
                to={`/activities/${activity.id}`}
                className="font-medium underline decoration-accent-DEFAULT decoration-2 underline-offset-2 hover:decoration-current focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
              >
                {title(activity)}
              </Link>
            ) : (
              <span />
            ),
          }}
        />
      </p>
    )
  })
  return (
    <div className="mt-2 space-y-1 border-t border-neutral-200 pt-2 text-sm dark:border-neutral-700">{messages}</div>
  )
}
