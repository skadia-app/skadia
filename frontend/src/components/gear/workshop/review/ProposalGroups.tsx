import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopProposal } from '@/api/workshop'
import { MAX_WORKSHOP_CHANGES } from '@/api/workshopGuard'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { assignmentRoleLabel } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { partStatusLabels } from '../partPresentation'
import { inputClass, PrimaryAction, secondaryClass } from '../controls'
import { partDate, workshopDay } from '../dates'
import { ActivityName } from './ActivityName'
import { reviewChange } from './reviewModel'
import type { ReviewStart } from './reviewTypes'

export interface ProposalGroupsProps {
  proposals: readonly WorkshopProposal[]
  zone: string
  disabled: boolean
  gearName: (id: string) => string
  onActivity?: (id: string) => void
  /** Corrects the status the equipment had when the activity started. */
  onStatus: (proposal: WorkshopProposal) => void
  onReview: ReviewStart
}

/** Entries a group shows without being opened. */
const shortList = 5

/** Proposed assignments per equipment: one period, its totals and the exceptions are confirmed together. */
export function ProposalGroups({ proposals, ...props }: ProposalGroupsProps) {
  const groups = groupedBy(proposals, 'gearId')
  const candidates = groupedBy(proposals, 'activityId')
  return [...groups].map(([gearId, list]) => (
    <ProposalGroup
      key={gearId}
      gearId={gearId}
      proposals={list}
      others={proposal =>
        (candidates.get(proposal.activityId) ?? [])
          .filter(other => other.gearId !== gearId && other.role === 'primary')
          .map(other => props.gearName(other.gearId))
      }
      {...props}
    />
  ))
}

function groupedBy(proposals: readonly WorkshopProposal[], key: 'gearId' | 'activityId') {
  const groups = new Map<string, WorkshopProposal[]>()
  for (const proposal of proposals) {
    const group = groups.get(proposal[key])
    if (group) group.push(proposal)
    else groups.set(proposal[key], [proposal])
  }
  return groups
}

/** Only an unambiguous proposal on active equipment is selected by itself; everything else needs a look. */
function clear(proposal: WorkshopProposal) {
  return proposal.reason === 'unconfirmed' && proposal.state === 'active'
}

function ProposalGroup({
  gearId,
  proposals,
  zone,
  disabled,
  gearName,
  others,
  onActivity,
  onStatus,
  onReview,
}: ProposalGroupsProps & { gearId: string; others: (proposal: WorkshopProposal) => string[] }) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const units = useUnitFormatters()
  const day = (proposal: WorkshopProposal) => workshopDay(zone, new Date(proposal.startedAt))
  const days = proposals.map(day).sort()
  // An empty limit stands for the first or last proposed day, also when more proposals arrive.
  const [from, setFrom] = useState('')
  const [through, setThrough] = useState('')
  const [choices, setChoices] = useState<ReadonlyMap<string, boolean>>(new Map())
  const start = from || days[0]
  const end = through || days[days.length - 1]
  const listed = proposals.filter(proposal => day(proposal) >= start && day(proposal) <= end)
  const chosen = (proposal: WorkshopProposal) => choices.get(proposal.activityId) ?? clear(proposal)
  const selected = listed.filter(chosen)
  const confirmable = selected.filter(proposal => proposal.state === 'active')
  const open = listed.filter(proposal => !clear(proposal)).length
  const sum = (metric: 'distance_m' | 'moving_time_s') =>
    selected.reduce((total, proposal) => total + (proposal.usage?.[metric] ?? 0), 0)
  const usage = (distance: number, time: number) =>
    [
      distance > 0 && formatUsageMetric('distance_m', distance, units),
      time > 0 && formatUsageMetric('moving_time_s', time, units),
    ].filter(Boolean)
  const date = (at: string) => partDate(at, zone, units.options.locale, true)
  const name = gearName(gearId)

  function toggle(list: readonly WorkshopProposal[], value: boolean) {
    setChoices(current => new Map([...current, ...list.map(proposal => [proposal.activityId, value] as const)]))
  }
  const withoutStatus =
    confirmable.length < selected.length
      ? t('workshop.review.assignment.withoutStatus', { count: selected.length - confirmable.length })
      : undefined
  function decide(list: readonly WorkshopProposal[], decision: 'approve' | 'reject') {
    onReview(
      list
        .slice(0, MAX_WORKSHOP_CHANGES)
        .map(proposal =>
          reviewChange(
            'assignmentReview',
            { kind: 'gear', id: gearId },
            { review: { activityId: proposal.activityId, decision } },
          ),
        ),
    )
  }

  return (
    <li className="space-y-2 py-3">
      <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
        <h4 className="min-w-0 wrap-anywhere font-semibold">{name}</h4>
        {days[0] !== days[days.length - 1] && (
          <div className="grid grid-cols-2 gap-2">
            {(
              [
                ['from', start, setFrom],
                ['through', end, setThrough],
              ] as const
            ).map(([key, value, set]) => (
              <label key={key} className="grid gap-1 text-xs font-medium">
                {t(`workshop.range.${key}`)}
                <input
                  type="date"
                  className={inputClass}
                  value={value}
                  min={key === 'from' ? days[0] : start}
                  max={key === 'from' ? end : days[days.length - 1]}
                  onChange={event => set(event.target.value)}
                />
              </label>
            ))}
          </div>
        )}
      </div>
      <p className="tabular-nums" role="status">
        {[
          t('workshop.review.assignment.selected', { count: listed.length, selected: selected.length }),
          ...usage(sum('distance_m'), sum('moving_time_s')),
        ].join(' · ')}
      </p>
      {open > 0 && (
        <p className="text-xs text-amber-800 dark:text-amber-300">
          {t('workshop.review.assignment.open', { count: open })}
        </p>
      )}
      <details open={proposals.length <= shortList}>
        <summary className="cursor-pointer rounded text-sm font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
          {t('workshop.review.assignment.entries')}
        </summary>
        {listed.length > 1 && (
          <label className="mt-2 flex items-center gap-2 text-xs">
            <input
              type="checkbox"
              className="accent-accent-DEFAULT"
              checked={listed.length > 0 && selected.length === listed.length}
              onChange={event => toggle(listed, event.target.checked)}
            />
            {t('workshop.review.assignment.all')}
          </label>
        )}
        <ul className="mt-1 divide-y divide-neutral-100 dark:divide-neutral-800">
          {listed.map(proposal => {
            const title = proposal.title || date(proposal.startedAt)
            return (
              <li key={proposal.activityId} className="flex items-start gap-2 py-1.5">
                <input
                  type="checkbox"
                  className="mt-1 accent-accent-DEFAULT"
                  aria-label={t('workshop.review.assignment.select', { title, date: date(proposal.startedAt) })}
                  checked={chosen(proposal)}
                  onChange={event => toggle([proposal], event.target.checked)}
                />
                <div className="min-w-0 flex-1">
                  <ActivityName title={title} id={proposal.activityId} onActivity={onActivity} />
                  <p className="text-xs tabular-nums text-neutral-600 dark:text-neutral-400">
                    {[
                      date(proposal.startedAt),
                      proposal.role !== 'primary' &&
                        assignmentRoleLabel(schema, proposal.role, supportedLanguageFrom(i18n.language)),
                      ...usage(proposal.usage?.distance_m ?? 0, proposal.usage?.moving_time_s ?? 0),
                      proposal.parts > 0 && t('workshop.review.assignment.parts', { count: proposal.parts }),
                    ]
                      .filter(Boolean)
                      .join(' · ')}
                  </p>
                  <p
                    className={`text-xs ${clear(proposal) ? 'text-neutral-600 dark:text-neutral-400' : 'text-amber-800 dark:text-amber-300'}`}
                  >
                    {t(`workshop.review.assignment.reason.${proposal.reason}`, {
                      others: others(proposal).join(', '),
                      date: date(proposal.proposedStart),
                      state: t(partStatusLabels[proposal.state]),
                    })}
                  </p>
                </div>
                {proposal.state !== 'active' && (
                  <button
                    type="button"
                    className={secondaryClass}
                    disabled={disabled}
                    onClick={() => onStatus(proposal)}
                  >
                    {t('workshop.review.fact.status')}
                  </button>
                )}
              </li>
            )
          })}
        </ul>
      </details>
      {listed.some(proposal => proposal.parts > 0) && (
        <p className="text-xs text-neutral-600 dark:text-neutral-400">
          {t('workshop.review.assignment.counts', { gear: name })}
        </p>
      )}
      {confirmable.length > 0 && withoutStatus && (
        <p className="text-xs text-amber-800 dark:text-amber-300">{withoutStatus}</p>
      )}
      {selected.length > MAX_WORKSHOP_CHANGES && (
        <p className="text-xs text-neutral-600 dark:text-neutral-400">
          {t('workshop.review.assignment.limit', { max: MAX_WORKSHOP_CHANGES })}
        </p>
      )}
      <div className="flex flex-wrap items-center justify-end gap-2">
        <PrimaryAction
          problem={
            disabled
              ? t('workshop.editor.errors.loading')
              : !selected.length
                ? t('workshop.review.assignment.chooseOne')
                : confirmable.length
                  ? undefined
                  : withoutStatus
          }
          label={t('workshop.review.assignment.approve', { count: Math.min(confirmable.length, MAX_WORKSHOP_CHANGES) })}
          onAction={() => decide(confirmable, 'approve')}
        >
          <button
            type="button"
            className={secondaryClass}
            disabled={disabled || !selected.length}
            onClick={() => decide(selected, 'reject')}
          >
            {t('workshop.review.assignment.reject', { count: Math.min(selected.length, MAX_WORKSHOP_CHANGES) })}
          </button>
        </PrimaryAction>
      </div>
    </li>
  )
}
