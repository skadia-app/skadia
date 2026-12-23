import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { RotationMemberView, RotationView, WorkshopRow } from '@/api/workshop'
import { ChangeTime, type ChangeTimeValue } from '../ChangeTime'
import { compareChangeInstants, resolveChangeTime, type ResolvedChangeTime } from '../changeTimeValue'
import { CareForm, mutedClass } from '../controls'
import { formatChangeInstant } from '../dates'
import { useCareEditorRecords } from '../maintenance/useCareEditorRecords'
import { WorkshopDialog } from '../WorkshopDialog'
import { SpeedField } from './SpeedField'
import { speedMisfit, typedSpeeds } from './rotationModel'

/** Asks when the next part of a rotation was mounted and for whatever is still open about it. */
export function SwapDialog({
  gear,
  group,
  row,
  zone,
  from,
  name,
  asksSpeed,
  drive,
  onSwap,
  onClose,
}: {
  gear: WorkshopRow
  group: RotationView
  row: RotationMemberView
  zone: string
  /** The part that comes off. */
  from?: string
  /** The part that goes on. */
  name: string
  /** Its number of speeds is not recorded yet. */
  asksSpeed: boolean
  /** The number of speeds it has to match, if known. */
  drive?: number
  onSwap: (time: Extract<ResolvedChangeTime, { ok: true }>, speeds?: number) => void
  onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const [time, setTime] = useState<ChangeTimeValue>({ mode: 'now' })
  const [typedSpeed, setTypedSpeed] = useState('')
  const { records, state } = useCareEditorRecords({ kind: 'event', target: gear.target }, gear)
  const context = { zone, activities: records.activities, operations: records.operations }
  const speeds = asksSpeed ? typedSpeeds(typedSpeed) : undefined
  const mountedSince = group.rows.find(item => item.partId === group.occupantPartId)?.installation?.start
  // A missing number is asked for here; everything else is only pointed out.
  const notes = new Set(
    row.candidate.confirmations
      ?.filter(code => code !== 'unknownSpeed' || !asksSpeed)
      .map(code =>
        t(
          code === 'wearWarning'
            ? 'workshop.rotation.confirmWear'
            : code === 'unknownSpeed'
              ? 'workshop.rotation.confirmSpeed'
              : 'workshop.rotation.confirmFit',
        ),
      ),
  )

  function problem() {
    if (asksSpeed && speeds === undefined) return t('workshop.rotation.missingSpeeds', { name })
    if (asksSpeed && speedMisfit(speeds, drive, t)) return speedMisfit(speeds, drive, t)
    const resolved = resolveChangeTime(time, context)
    if (!resolved.ok) return t('workshop.editor.errors.time')
    if (from && mountedSince && compareChangeInstants(resolved.at, mountedSince) < 0)
      return t('workshop.rotation.beforeCurrent', {
        name: from,
        date: formatChangeInstant(mountedSince, i18n.language, zone),
      })
  }

  return (
    <WorkshopDialog
      title={t(group.occupantPartId ? 'workshop.rotation.replaceWith' : 'workshop.rotation.mountPart', { name })}
      onClose={onClose}
    >
      <CareForm
        onClose={onClose}
        problem={problem()}
        onSubmit={event => {
          event.preventDefault()
          const resolved = resolveChangeTime(time, context)
          if (!problem() && resolved.ok) onSwap(resolved, speeds)
        }}
      >
        {from && <p className={mutedClass}>{t('workshop.rotation.sequence', { from, to: name })}</p>}
        {[...notes].map(note => (
          <p key={note} className="text-sm">
            {note}
          </p>
        ))}
        {asksSpeed && <SpeedField name={name} value={typedSpeed} drive={drive} required onChange={setTypedSpeed} />}
        <ChangeTime value={time} onChange={setTime} allowDateOnly {...context} />
        {state}
      </CareForm>
    </WorkshopDialog>
  )
}
