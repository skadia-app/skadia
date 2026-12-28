import type { TFunction } from 'i18next'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopIssue, WorkshopMetric, WorkshopOpening, WorkshopTarget } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatChangeInstant } from './dates'
import { formatCostAmount } from './costs/ledgerCommands'
import { formatUsageMetric, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { localizeString, supportedLanguageFrom, type LocalizedString } from '@/i18n/localizedString'
import { PrimaryAction, secondaryClass } from './controls'
import { operationKindLabel, targetKindLabel } from './partPresentation'
import { bikeAnswer, bikeChoiceIssues, bikeIssueChoices, bikeIssueCode } from './issueMessages'
import { previewBikeIssue } from './previewBikeIssue'

/** Issues whose permitted answers the preview offers; the answer goes into the request decisions. */
export const choiceIssues = new Set([
  'mergeOpening',
  'openingReplacement',
  'mergeDuplicateEvent',
  'replacement_follower',
  'mountOverlap',
  ...bikeChoiceIssues,
])

/** The recorded mounting a stated one collides with: the part or assembly and its period. */
export function collidingMounting(
  { parameters, target }: WorkshopIssue,
  targetLabel: ((target: WorkshopTarget) => string | undefined) | undefined,
  zone: string,
  language: string,
  t: TFunction,
) {
  const { partId, start, end, gearId, parentId, until, resumes } = parameters ?? {}
  if (typeof start !== 'string') return undefined
  const instant = (at: string) => formatChangeInstant(at, language, zone, { dayAtMidnight: true })
  return {
    name:
      (typeof partId === 'string' && targetLabel?.({ kind: 'part', id: partId })) || t('workshop.changes.targets.part'),
    /** Where it is recorded, and whether it is another part than the one the change is about. */
    place:
      (typeof gearId === 'string' && targetLabel?.({ kind: 'gear', id: gearId })) ||
      (typeof parentId === 'string' && targetLabel?.({ kind: 'part', id: parentId })) ||
      undefined,
    other: partId !== target.id,
    until: typeof until === 'string' ? instant(until) : undefined,
    /** It ends where it begins. */
    none: until === start,
    /** It goes on from here, because a later entry states it again. */
    resumes: typeof resumes === 'string' ? instant(resumes) : undefined,
    start: instant(start),
    period: `${instant(start)} – ${typeof end === 'string' ? instant(end) : t('workshop.header.today')}`,
  }
}

interface ChoiceEvent {
  kind?: string
  at?: string
  amount?: string
  currency?: string
}

interface OpeningAlternative {
  choice: string
  origin?: WorkshopTarget
  value?: number
  at?: string
  total?: number
}

export interface IssueChoiceProps {
  issue: WorkshopIssue
  zone: string
  targetLabel?: (target: WorkshopTarget) => string | undefined
  disabled?: boolean
  onChoose: (choice: string) => void
}

/** One question of a preview, e.g. which opening balance a merged record keeps. */
export function IssueChoice({ issue, zone, targetLabel, disabled, onChoose }: IssueChoiceProps) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const parameters = issue.parameters ?? {}
  const name = targetLabel?.(issue.target) ?? t(targetKindLabel(issue.target.kind))

  const kind = (value: unknown) => t(operationKindLabel(String(value)))

  function opening(value: unknown) {
    const metric = parameters.metric as WorkshopMetric
    const balance = value as WorkshopOpening | undefined
    return balance ? formatUsageMetric(metric, balance.value, units) : '—'
  }
  function event(value: unknown) {
    const entry = (value ?? {}) as ChoiceEvent
    return [
      entry.kind && kind(entry.kind),
      entry.at && formatChangeInstant(entry.at, i18n.language, zone),
      entry.amount && formatCostAmount(entry.amount, entry.currency, i18n.language),
    ]
      .filter(Boolean)
      .join(' · ')
  }

  let question: string
  let label: (choice: string) => string
  const bikeCode = bikeIssueCode(issue.code)
  const choices = bikeCode ? bikeIssueChoices(bikeCode, issue.choices) : issue.choices
  if (bikeCode) {
    const context = previewBikeIssue(issue, targetLabel, zone, i18n.language, t)
    question = t(`workshop.bike.questions.${bikeCode}`, { name })
    const slots = parameters.transferSlots as Record<string, LocalizedString> | undefined
    label = choice => {
      const { action, slot } = bikeAnswer(choice)
      const text = t(`workshop.bike.choices.${action}`, {
        ...context,
        other: context.other ?? t('workshop.bike.otherPart'),
      })
      return slot ? `${text} · ${localizeString(slots?.[slot], supportedLanguageFrom(i18n.language)) || slot}` : text
    }
  } else if (issue.code === 'openingReplacement') {
    const metric = parameters.metric as WorkshopMetric
    const alternatives = (parameters.alternatives ?? []) as OpeningAlternative[]
    question = t('workshop.changes.choices.opening', { metric: t(usageMetricLabels[metric]), name })
    label = choice => {
      const alternative = alternatives.find(item => item.choice === choice)
      const total = formatUsageMetric(metric, alternative?.total, units)
      if (choice === 'none') return t('workshop.changes.choices.openingReplacement.none', { total })
      const origin = alternative?.origin
      return t('workshop.changes.choices.openingReplacement.balance', {
        origin: origin ? (targetLabel?.(origin) ?? t(targetKindLabel(origin.kind))) : t('gearPages.common.unknown'),
        value: formatUsageMetric(metric, alternative?.value, units),
        at: alternative?.at ? formatChangeInstant(alternative.at, i18n.language, zone, { dayAtMidnight: true }) : '—',
        total,
      })
    }
  } else if (issue.code === 'mergeOpening') {
    question = t('workshop.changes.choices.opening', {
      metric: t(`workshop.care.metrics.${String(parameters.metric)}`),
      name,
    })
    label = choice =>
      t(`workshop.changes.choices.openingChoice.${choice}`, {
        value: opening(choice === 'source' ? parameters.source : parameters.primary),
      })
  } else if (issue.code === 'replacement_follower') {
    // A later entry on a part whose installation the change removes; keeping it is the only answer here.
    question = t('workshop.changes.choices.follower', {
      kind: kind(parameters.kind),
      at: typeof parameters.at === 'string' ? formatChangeInstant(parameters.at, i18n.language, zone) : '—',
      name,
    })
    label = choice => t([`workshop.changes.choices.followerChoice.${choice}`, 'workshop.changes.issues.other'])
  } else if (issue.code === 'mountOverlap') {
    const other = collidingMounting(issue, targetLabel, zone, i18n.language, t)
    question = t(`workshop.changes.choices.mounting.${parameters.later ? 'later' : 'earlier'}`, {
      name,
      other: other?.name,
      start: other?.start,
      period: other?.period,
    })
    label = choice => t([`workshop.changes.choices.mountingChoice.${choice}`, 'workshop.changes.issues.other'])
  } else {
    question = t('workshop.changes.choices.event', {
      source: event(parameters.source),
      primary: event(parameters.primary),
    })
    label = choice => t([`workshop.changes.choices.eventChoice.${choice}`, 'workshop.changes.issues.other'])
  }

  if (!choices?.length) return null
  return (
    <fieldset className="space-y-2 rounded-lg border border-neutral-200 px-3 py-2 text-sm dark:border-neutral-700">
      <legend className="px-1 font-medium">{question}</legend>
      {bikeCode === 'bikeHandlebar' || bikeCode === 'bikeDirect' ? (
        <TransferChoice choices={choices} label={label} disabled={disabled} onChoose={onChoose} />
      ) : (
        <div className="flex flex-wrap gap-2">
          {choices.map(choice => (
            <button
              key={choice}
              type="button"
              className={`${secondaryClass} justify-start text-start`}
              disabled={disabled}
              onClick={() => onChoose(choice)}
            >
              {label(choice)}
            </button>
          ))}
        </div>
      )}
    </fieldset>
  )
}

function TransferChoice({
  choices,
  label,
  disabled,
  onChoose,
}: Pick<IssueChoiceProps, 'disabled' | 'onChoose'> & {
  choices: string[]
  label: (choice: string) => string
}) {
  const { t } = useTranslation()
  const name = useId()
  const [selected, setSelected] = useState(choices.includes('stay') ? 'stay' : '')
  return (
    <div className="grid justify-items-start gap-2">
      {choices.map(choice => (
        <label key={choice} className="flex cursor-pointer items-center gap-2">
          <input
            type="radio"
            className="accent-accent-DEFAULT"
            name={name}
            value={choice}
            disabled={disabled}
            checked={selected === choice}
            onChange={() => setSelected(choice)}
          />
          {label(choice)}
        </label>
      ))}
      <PrimaryAction
        busy={disabled && t('common.loading')}
        problem={choices.includes(selected) ? undefined : t('workshop.bike.chooseTransfer')}
        label={t('common.confirm')}
        onAction={() => onChoose(selected)}
      />
    </div>
  )
}
