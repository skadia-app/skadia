import type { TFunction } from 'i18next'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, WorkshopOpening, WorkshopSpan, WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { defaultCareName } from '@/lib/careNames'
import { assignmentRoleLabel } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { compareChangeInstants } from '../changeTimeValue'
import { formatUsageMetric, readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { operationKindLabel, partPositionLabel } from '../partPresentation'
import { inlineLinkClass, PrimaryAction, secondaryClass } from '../controls'
import { partDate } from '../dates'
import { useAmountText } from '../costs/PostingFacts'
import { ReceiptLinks } from '../costs/ReceiptControls'
import { ReviewMountFields, type ReviewMountDraft } from './ReviewInputs'
import {
  addReplacedMount,
  addReviewEvent,
  amendConversion,
  reviewMountChanges,
  reviewMountProblem,
} from './reviewModel'
import type {
  ReviewChange,
  ReviewConversion,
  ReviewConversionEvent,
  ReviewConversionInput,
  ReviewImpactProps,
} from './reviewTypes'

const stale = {
  conversionStaleActivity: 'additionalActivities',
  conversionStaleChild: 'childIds',
  conversionStaleMount: 'replacedMounts',
  conversionStaleEvent: 'eventChoices',
  conversionInvalidEventChoice: 'eventChoices',
} as const
const conversionCodes = new Set([
  'conversionOpening',
  'conversionDuplicateEvent',
  'conversionCostConflict',
  'conversionAdditionalActivity',
  'conversionMissingActivity',
  'conversionStatusConflict',
  'conversionOverrideConflict',
  'conversionReplacedMount',
  'conversionChild',
  'conversionCounterConflict',
  'conversionRule',
  'conversionProcessing',
  'conversionPendingAssignment',
  'conversionRunningJob',
  'conversionSetup',
  'conversionRotation',
  'conversionDocumentProcessing',
  'conversionProposal',
  ...Object.keys(stale),
])

interface ReviewConflict {
  code: string
  activityId?: string
  partId?: string
  mount?: WorkshopSpan
  source?: ReviewConversionEvent
  target?: ReviewConversionEvent
}

export function ReviewImpact({ preview, changes, onAmend, inventory = [], zone = 'UTC', ...links }: ReviewImpactProps) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const conversions =
    preview.operations?.flatMap(op =>
      op.kind === 'conversion' && op.data?.conversion ? [op.data.conversion as ReviewConversion] : [],
    ) ?? []
  const issues = preview.issues?.filter(issue => conversionCodes.has(issue.code)) ?? []
  const declared = new Map(
    preview.operations?.flatMap(op =>
      op.kind === 'create' && op.data?.identity ? [[op.target.id, op.data.identity.name] as const] : [],
    ),
  )
  const name = (id: string, fallback = 'workshop.review.legacy.unknownName') =>
    inventory.find(row => row.target.id === id)?.name ?? declared.get(id) ?? preview.names?.[id]?.name ?? t(fallback)
  if (!conversions.length && !issues.length) return null

  return (
    <div className="space-y-4">
      {conversions.map(conversion => (
        <section
          key={conversion.sourceGearId}
          className="space-y-2 rounded-lg border border-neutral-200 p-3 text-sm dark:border-neutral-800"
          aria-label={t('workshop.review.conversion.impacts')}
        >
          <h3 className="font-semibold">
            {t(`workshop.review.conversion.${conversion.action}`)} · {name(conversion.sourceGearId)}
          </h3>
          {conversion.action !== 'keep' && (
            <p>
              {t('workshop.review.conversion.targetEffect', {
                name: name(conversion.partId ?? '', 'workshop.parts.unnamedPart'),
              })}
            </p>
          )}
          {!!conversion.assignments?.length && (
            <details>
              <summary className="cursor-pointer">
                {t('workshop.review.conversion.assignments', { count: conversion.assignments.length })}
              </summary>
              <ul className="mt-1 space-y-1 text-xs">
                {conversion.assignments.map(assignment => (
                  <li key={`${assignment.activityId}:${assignment.roleKey}`}>
                    {assignmentRoleLabel(schema, assignment.roleKey, language) ?? t('gearPages.common.unknown')}
                    {links.onActivity && (
                      <>
                        {' · '}
                        <button
                          type="button"
                          className={inlineLinkClass}
                          onClick={() => links.onActivity?.(assignment.activityId)}
                        >
                          {t('workshop.review.openActivity')}
                        </button>
                      </>
                    )}
                  </li>
                ))}
              </ul>
            </details>
          )}
          {!!conversion.documentIds?.length && <DocumentLinks ids={conversion.documentIds} />}
        </section>
      ))}
      {issues.map(issue => {
        const conflict = issue.parameters?.conflict as ReviewConflict | undefined
        const conversion = conversions.find(item => item.sourceGearId === issue.target.id)
        const amend =
          changes &&
          onAmend &&
          ((update: (input: ReviewConversionInput) => ReviewConversionInput) =>
            onAmend(amendConversion(changes, issue.target.id, update)))
        const source = issue.parameters?.source as Partial<Record<WorkshopMetric, WorkshopOpening>> | undefined
        const target = issue.parameters?.target as Partial<Record<WorkshopMetric, WorkshopOpening>> | undefined
        const dependency = typeof issue.parameters?.id === 'string' ? issue.parameters.id : undefined
        const ruleId = typeof issue.parameters?.ruleId === 'string' ? issue.parameters.ruleId : undefined
        const openActivityId =
          conflict?.activityId ??
          (issue.code === 'conversionProcessing' || issue.code === 'conversionPendingAssignment'
            ? dependency
            : undefined)
        const activityId = conflict?.activityId
        const mount = conflict?.mount
        const child = conflict?.partId
        const from = conflict?.source
        const to = conflict?.target
        const staleField = stale[issue.code as keyof typeof stale]
        return (
          <section
            key={issue.key}
            className="space-y-2 rounded-lg border border-amber-200 p-3 text-sm dark:border-amber-800"
            aria-label={t(`workshop.review.issue.${issue.code}`)}
          >
            <h4 className="font-semibold">{t(`workshop.review.issue.${issue.code}`)}</h4>
            {ruleId && (
              <p className="wrap-anywhere">
                {typeof issue.parameters?.name === 'string' ? issue.parameters.name : ruleId} ·{' '}
                {t(issue.parameters?.active ? 'common.active' : 'common.inactive')}
              </p>
            )}
            {issue.code === 'conversionProposal' && typeof issue.parameters?.name === 'string' && (
              <p className="wrap-anywhere">{issue.parameters.name}</p>
            )}
            {ruleId && links.onRules && (
              <button type="button" className={secondaryClass} onClick={() => links.onRules?.(ruleId)}>
                {t('workshop.review.openRules')}
              </button>
            )}
            {openActivityId && links.onActivity && (
              <button type="button" className={secondaryClass} onClick={() => links.onActivity?.(openActivityId)}>
                {t('workshop.review.openActivity')}
              </button>
            )}
            {child && links.onPart && (
              <button type="button" className={secondaryClass} onClick={() => links.onPart?.(child)}>
                {name(child)}
              </button>
            )}
            {issue.code === 'conversionOpening' && source && target && amend && (
              <OpeningChoices
                source={source}
                target={target}
                zone={zone}
                onSave={openingChoices =>
                  amend(input => ({ ...input, openingChoices: { ...input.openingChoices, ...openingChoices } }))
                }
              />
            )}
            {issue.code === 'conversionAdditionalActivity' && activityId && amend && (
              <button
                type="button"
                className={secondaryClass}
                onClick={() =>
                  amend(input => ({
                    ...input,
                    additionalActivities: [...new Set([...(input.additionalActivities ?? []), activityId])],
                  }))
                }
              >
                {t('workshop.review.conversion.acceptActivity')}
              </button>
            )}
            {issue.code === 'conversionChild' && child && amend && (
              <button
                type="button"
                className={secondaryClass}
                onClick={() =>
                  amend(input => ({ ...input, childIds: [...new Set([...(input.childIds ?? []), child])] }))
                }
              >
                {t('workshop.review.conversion.acceptChild')}
              </button>
            )}
            {issue.code === 'conversionReplacedMount' && mount && (
              <>
                <p className="text-xs">
                  {name(mount.gearId, 'workshop.review.gear')} ·{' '}
                  {partPositionLabel(mount.position, undefined, language, schema)} ·{' '}
                  {partDate(mount.start, zone, units.options.locale, true)}
                  {mount.end && ` – ${partDate(mount.end, zone, units.options.locale, true)}`}
                </p>
                {amend && (
                  <button
                    type="button"
                    className={secondaryClass}
                    onClick={() => amend(input => addReplacedMount(input, mount))}
                  >
                    {t('workshop.review.conversion.acceptMount')}
                  </button>
                )}
              </>
            )}
            {!!from && !!to && (
              <div className="grid gap-2 sm:grid-cols-2">
                <EventSummary event={from} zone={zone} name={name} title={t('workshop.review.conversion.source')} />
                <EventSummary event={to} zone={zone} name={name} title={t('workshop.review.conversion.destination')} />
              </div>
            )}
            {!!from && !!to && amend && (
              <div className="flex flex-wrap gap-2">
                {issue.code === 'conversionDuplicateEvent' && (
                  <button
                    type="button"
                    className={secondaryClass}
                    onClick={() =>
                      amend(input =>
                        addReviewEvent(input, { source: from.record, target: to.record, decision: 'same' }),
                      )
                    }
                  >
                    {t('workshop.review.conversion.sameEvent')}
                  </button>
                )}
                <button
                  type="button"
                  className={secondaryClass}
                  onClick={() =>
                    amend(input =>
                      addReviewEvent(input, { source: from.record, target: to.record, decision: 'separate' }),
                    )
                  }
                >
                  {t('workshop.review.conversion.separateEvents')}
                </button>
              </div>
            )}
            {staleField && amend && (
              <button
                type="button"
                className={secondaryClass}
                onClick={() => amend(input => ({ ...input, [staleField]: undefined }))}
              >
                {t('workshop.review.conversion.recheck')}
              </button>
            )}
            {issue.code === 'conversionMissingActivity' && conversion && changes && onAmend && (
              <MissingMountEditor
                conversion={conversion}
                zone={zone}
                inventory={inventory}
                changes={changes}
                onAmend={onAmend}
              />
            )}
          </section>
        )
      })}
    </div>
  )
}

function OpeningChoices({
  source,
  target,
  zone,
  onSave,
}: {
  source: Partial<Record<WorkshopMetric, WorkshopOpening>>
  target: Partial<Record<WorkshopMetric, WorkshopOpening>>
  zone: string
  onSave: (values: Partial<Record<WorkshopMetric, 'source' | 'target'>>) => void
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const id = useId()
  const [values, setValues] = useState<Partial<Record<WorkshopMetric, 'source' | 'target'>>>({})
  const metrics = readingMetrics.filter(metric => {
    const left = source[metric],
      right = target[metric]
    return (
      left &&
      right &&
      (left.value !== right.value ||
        compareChangeInstants(left.at, right.at) !== 0 ||
        left.estimated !== right.estimated)
    )
  })
  if (!metrics.length) return null
  return (
    <div className="space-y-2">
      {metrics.map(metric => (
        <fieldset className="rounded-lg border border-neutral-200 p-2 dark:border-neutral-800" key={metric}>
          <legend className="px-1 text-sm font-medium">{t(usageMetricLabels[metric])}</legend>
          <div className="grid gap-2 sm:grid-cols-2">
            {(['source', 'target'] as const).map(side => {
              const item = (side === 'source' ? source : target)[metric]
              if (!item) return null
              return (
                <label key={side} className="flex items-baseline gap-1.5 text-xs">
                  <input
                    className="accent-accent-DEFAULT"
                    name={`${id}-${metric}`}
                    type="radio"
                    checked={values[metric] === side}
                    onChange={() => setValues(previous => ({ ...previous, [metric]: side }))}
                  />
                  <span>
                    {t(
                      side === 'source'
                        ? 'workshop.review.conversion.source'
                        : 'workshop.review.conversion.destination',
                    )}{' '}
                    · {formatUsageMetric(metric, item.value, units)} · {partDate(item.at, zone, units.options.locale)}
                    {item.estimated && ` · ${t('workshop.review.fact.estimated')}`}
                  </span>
                </label>
              )
            })}
          </div>
        </fieldset>
      ))}
      <div className="flex flex-wrap items-center gap-2">
        <PrimaryAction
          problem={metrics.every(metric => values[metric]) ? undefined : t('workshop.review.problems.readings')}
          onAction={() => onSave(values)}
        />
      </div>
    </div>
  )
}

/** Names an event by its work, measurement or kind of booking instead of the keys of the record. */
function eventLabel({ kind, key }: ReviewConversionEvent, t: TFunction, language: string) {
  if (kind === 'posting') return t([`workshop.costs.kinds.${key}`, 'workshop.costs.fields.posting'])
  const name = key && defaultCareName(key, language)
  return name || t(operationKindLabel(kind === 'measurement' ? 'measurementPoint' : kind))
}

function EventSummary({
  event,
  title,
  zone,
  name,
}: {
  event: ReviewConversionEvent
  title: string
  zone: string
  name: (id: string) => string
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const amountText = useAmountText()
  const amount = event.amount || (event.hundredths === undefined ? undefined : (event.hundredths / 100).toFixed(2))
  return (
    <div className="min-w-0 space-y-1 rounded-lg border border-neutral-200 p-2 text-xs dark:border-neutral-800">
      <p className="font-semibold">{title}</p>
      <p className="wrap-anywhere">
        {eventLabel(event, t, i18n.language)}
        {event.at && ` · ${partDate(event.at, zone, units.options.locale, true)}`}
      </p>
      {amount && <p>{amountText({ amount, currency: event.currency })}</p>}
      {event.payerGearId && <p>{t('workshop.review.conversion.payer', { name: name(event.payerGearId) })}</p>}
      {!!event.documentIds?.length && <DocumentLinks ids={event.documentIds} />}
    </div>
  )
}

function DocumentLinks({ ids }: { ids: readonly string[] }) {
  const { t } = useTranslation()
  const named = ids.map((id, index) => ({
    id,
    title: t('workshop.review.documentNumber', { number: index + 1 }),
    deleted: false,
  }))
  return (
    <div className="space-y-1">
      <p className="text-xs font-medium">{t('gearPages.documents.title')}</p>
      <ReceiptLinks ids={ids} receipts={named} />
    </div>
  )
}

function MissingMountEditor({
  conversion,
  zone,
  inventory,
  changes,
  onAmend,
}: {
  conversion: ReviewConversion
  zone: string
  inventory: readonly WorkshopRow[]
  changes: readonly ReviewChange[]
  onAmend: (changes: readonly ReviewChange[]) => void
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const schema = useGearSchema()
  const [mount, setMount] = useState<ReviewMountDraft>({
    key: 'preview-mount',
    gearId: '',
    slot: '',
    from: '',
    hasEnd: false,
  })
  if (!open)
    return (
      <button type="button" className={secondaryClass} onClick={() => setOpen(true)}>
        {t('workshop.review.conversion.addMount')}
      </button>
    )
  const part = inventory.find(row => row.target.kind === 'part' && row.target.id === conversion.partId) ?? {
    typeKey: conversion.sourceTypeKey,
  }
  const problem = reviewMountProblem([mount], schema, part)
  function apply() {
    if (problem) return
    const index = changes.findIndex(
      change => change.kind === 'conversion' && change.target.id === conversion.sourceGearId,
    )
    if (index < 0) return
    const input = (changes[index].data as { conversion: ReviewConversionInput }).conversion
    if (!input.partId) return
    const target =
      input.action === 'convert'
        ? ({ kind: 'part', localRef: input.partId } as const)
        : ({ kind: 'part', id: input.partId } as const)
    const adjusted = changes.map(change =>
      change.kind === 'create' &&
      change.target.localRef === input.partId &&
      compareChangeInstants(change.at, mount.from) > 0
        ? { ...change, at: mount.from }
        : change,
    )
    onAmend([...adjusted.slice(0, index), ...reviewMountChanges(target, [mount]), ...adjusted.slice(index)])
  }
  return (
    <div className="space-y-2">
      <ReviewMountFields
        mount={mount}
        inventory={inventory}
        part={part}
        zone={zone}
        sourceId={conversion.sourceGearId}
        onChange={setMount}
      />
      <div className="flex flex-wrap items-center gap-2">
        <PrimaryAction problem={problem && t(problem)} onAction={apply} />
      </div>
    </div>
  )
}
