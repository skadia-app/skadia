import { useTranslation } from 'react-i18next'
import type { WorkshopSpan } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { assignmentRoleLabel } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { partPositionLabel } from '../partPresentation'
import { inlineLinkClass, secondaryClass } from '../controls'
import { partDate } from '../dates'
import { ReceiptLinks } from '../costs/ReceiptControls'
import { addReplacedMount, amendConversion } from './reviewModel'
import type { ReviewConversion, ReviewConversionInput, ReviewImpactProps } from './reviewTypes'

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
        const amend =
          changes &&
          onAmend &&
          ((update: (input: ReviewConversionInput) => ReviewConversionInput) =>
            onAmend(amendConversion(changes, issue.target.id, update)))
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
            {staleField && amend && (
              <button
                type="button"
                className={secondaryClass}
                onClick={() => amend(input => ({ ...input, [staleField]: undefined }))}
              >
                {t('workshop.review.conversion.recheck')}
              </button>
            )}
          </section>
        )
      })}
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
