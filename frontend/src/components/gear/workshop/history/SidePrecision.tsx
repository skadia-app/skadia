import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopDirectSpan, WorkshopInterval, WorkshopTarget } from '@/api/workshop'
import { useGearSchema, type EffectiveGearSchema } from '@/lib/gearSchema'
import { compareChangeInstants, isPastInstant } from '../changeTimeValue'
import { CareForm, linkClass, mutedClass } from '../controls'
import { shifterSides } from '@/lib/generatedGearSchema'
import { bikeFamilyOf } from '../editor/catalog'
import { BikeSide } from '../editor/PositionFields'
import { mountedSpan } from '../mountedSpan'
import { ReviewTimeInput } from '../review/ReviewInputs'
import { holderOf } from '../rows'
import { WorkshopDialog } from '../WorkshopDialog'
import type { HistoryRow, WorkshopHistoryProps } from './types'

export function isShifter(schema: EffectiveGearSchema, part?: HistoryRow) {
  const { typeKey, identity, definition } = part ?? {}
  return !!typeKey && bikeFamilyOf(schema, { typeKey, identity, definition }) === 'shift_lever'
}

export function hasShifterSide(position?: string) {
  return position === shifterSides.left || position === shifterSides.right
}

export function IntervalSidePrecision({
  interval,
  holderLabel,
  onReview,
  ...props
}: Omit<SidePrecisionProps, 'span' | 'holderName' | 'onReview'> & {
  interval: WorkshopInterval
  holderLabel: (target: WorkshopTarget) => string | undefined
  onReview?: WorkshopHistoryProps['onReview']
}) {
  // A merged riding interval can start before its separately recorded side.
  if (!onReview || (interval.positionFrom && hasShifterSide(interval.position))) return null
  const span = interval.recorded
  const holder = span && holderOf(span)
  return (
    <SidePrecision
      {...props}
      key={JSON.stringify([interval.partId, span?.start, span?.end])}
      span={span}
      holderName={holder && holderLabel(holder)}
      onReview={onReview}
    />
  )
}

interface SidePrecisionProps {
  part?: HistoryRow
  span?: WorkshopDirectSpan
  holderName?: string
  zone: string
  takenOverAt?: string
  revision?: string
  onReview: WorkshopHistoryProps['onReview']
}

export function SidePrecision({ part, span, holderName, zone, takenOverAt, revision, onReview }: SidePrecisionProps) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  const [draft, setDraft] = useState<{ span: WorkshopDirectSpan; openedAt: string; revision?: string }>()
  const label = t('workshop.bike.preciseSide', { defaultValue: 'Specify side' })
  if (!part || !span || !holderOf(span) || hasShifterSide(span.bikePosition) || !isShifter(schema, part)) return null

  return (
    <>
      <button
        type="button"
        className={linkClass}
        onClick={() => setDraft({ span, openedAt: new Date().toISOString(), revision })}
      >
        {label}
      </button>
      {draft && (
        <SidePrecisionDialog
          {...draft}
          name={part.name}
          holderName={holderName}
          title={label}
          zone={zone}
          takenOverAt={takenOverAt}
          onClose={() => setDraft(undefined)}
          onReview={onReview}
        />
      )}
    </>
  )
}

function SidePrecisionDialog({
  span,
  openedAt,
  name,
  holderName,
  title,
  zone,
  takenOverAt,
  revision,
  onClose,
  onReview,
}: {
  span: WorkshopDirectSpan
  openedAt: string
  name: string
  holderName?: string
  title: string
  zone: string
  takenOverAt?: string
  revision?: string
  onClose: () => void
  onReview: WorkshopHistoryProps['onReview']
}) {
  const { t, i18n } = useTranslation()
  const initial = span.end ? undefined : openedAt
  const [enteredAt, setEnteredAt] = useState(initial ?? '')
  const [fromStart, setFromStart] = useState(false)
  const [bikePosition, setBikePosition] = useState('')
  const at = fromStart ? span.start : enteredAt
  const validTime =
    isPastInstant(at) &&
    compareChangeInstants(at, span.start) >= 0 &&
    (!span.end || compareChangeInstants(at, span.end) < 0)
  const problem = !hasShifterSide(bikePosition)
    ? t('workshop.bike.precisionChooseSide', { defaultValue: 'Choose a side.' })
    : !validTime
      ? t('workshop.bike.precisionTimeRange', { defaultValue: 'Choose a time within the mounting period.' })
      : undefined

  return (
    <WorkshopDialog title={title} onClose={onClose}>
      <CareForm
        problem={problem}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          if (problem) return
          onReview(
            [
              {
                kind: 'mounting',
                target: { kind: 'part', id: span.partId },
                at,
                data: {
                  mounting: {
                    start: span.start,
                    ...(span.parentId ? { parentId: span.parentId } : { gearId: span.gearId }),
                    slot: span.slot,
                    until: span.end,
                    bikePosition,
                    positionReason: 'precision',
                  },
                },
              },
            ],
            onClose,
            revision,
          )
        }}
      >
        <div className="space-y-0.5">
          <p className="text-sm font-medium">{[name, holderName].filter(Boolean).join(' · ')}</p>
          <p className={mutedClass}>{mountedSpan(span, { t, zone, locale: i18n.language, takenOverAt })}</p>
        </div>
        <BikeSide sides={shifterSides} value={bikePosition} onChange={setBikePosition} />
        <label className="flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            className="accent-accent-DEFAULT"
            checked={fromStart}
            onChange={event => setFromStart(event.target.checked)}
          />
          {t('workshop.bike.precisionFromStart', { defaultValue: 'From the start of the mounting' })}
        </label>
        <div hidden={fromStart}>
          <ReviewTimeInput
            label={t('workshop.bike.precisionAt', { defaultValue: 'Side known from' })}
            zone={zone}
            initial={initial}
            value={enteredAt}
            onChange={setEnteredAt}
          />
        </div>
      </CareForm>
    </WorkshopDialog>
  )
}
