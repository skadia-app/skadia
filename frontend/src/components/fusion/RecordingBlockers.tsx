import { Trans, useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { RecordingCase } from '@/api/importWizard'
import type { RecordingPreview } from '@/api/recordingGroups'
import { displayActivityTitle } from '@/lib/activityTitle'
import { deviceLabel } from '@/lib/deviceUtils'
import { fmtTime } from '@/lib/format'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

const messageKey = {
  multisport_leg: ['recordingCards.blockedLeg', 'recordingCards.blockedLegUnknown'],
  fusion_source: ['recordingCards.blockedSource', 'recordingCards.blockedSourceUnknown'],
} as const

export function RecordingBlockers({ item }: { item: RecordingCase }) {
  const { t } = useTranslation()
  const { formatDistanceCompact, formatElevation } = useUnitFormatters()
  const recordings = item.sides.flatMap(side => side.recordings)
  const title = (activity: Parameters<typeof displayActivityTitle>[0]) =>
    displayActivityTitle(activity, t('common.untitled'))

  const tileDetails = (r: RecordingPreview) => [
    deviceLabel(r.recording_device_name ?? r.source_device, r.source, r.original_file_format),
    Number.isFinite(Date.parse(r.started_at)) && fmtTime(r.started_at, r.timezone),
    formatDistanceCompact(r.distance_m, 2),
    formatElevation(r.elevation_gain_m),
  ]
  const labelWith = (r: RecordingPreview, count: number) => {
    const details = tileDetails(r).slice(0, count).filter(Boolean)
    return details.length ? `${title(r)} (${details.join(', ')})` : title(r)
  }

  // Several recordings often share a title. Add what their tiles show, at
  // first device and start time, until only one tile fits.
  function name(r: RecordingPreview) {
    const unique = [0, 2, 3].find(count => {
      const own = labelWith(r, count)
      return recordings.every(other => other === r || labelWith(other, count) !== own)
    })
    return labelWith(r, unique ?? 4)
  }

  const messages = (item.blockers ?? []).flatMap(({ recording_id, reason, activity }) => {
    const recording = recordings.find(r => r.id === recording_id)
    const keys = messageKey[reason]
    if (!recording || !keys) return []
    return (
      <p key={recording_id + ':' + activity?.id}>
        <Trans
          i18nKey={keys[activity ? 0 : 1]}
          components={{
            recording: <strong>{name(recording)}</strong>,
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
    <div className="mb-2 space-y-1 text-sm">
      {/* An older response names no recordings. */}
      {messages.length ? messages : <p>{t('recordingCards.blocked')}</p>}
    </div>
  )
}
