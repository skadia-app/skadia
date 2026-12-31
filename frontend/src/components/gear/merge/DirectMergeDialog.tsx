import { useId } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { ApiError } from '@/api/client'
import { mergeGear, previewGearMerge, type GearMergeRuleRef } from '@/api/gearMerge'
import { invalidateAfterGearChange } from '@/lib/gearInvalidation'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { mutedClass, PrimaryAction, primaryClass, secondaryClass } from '../workshop/controls'
import { MergeComparison, useMergeNames } from './MergeComparison'

const RULES_PATH = '/workshop/rules'

/** Reasons the server names when it cannot merge: in the preview, or as `gear_merge_<reason>`. */
export const MERGE_CONFLICT_REASONS = [
  'type',
  'scope',
  'purchase',
  'external_id',
  'attributes',
  'modifiers',
  'sport_predicates',
  'activities',
  'component_slot',
  'chain_rotation',
  'busy',
  'rules',
  'changed',
] as const

type MergeConflictReason = (typeof MERGE_CONFLICT_REASONS)[number] | 'generic'

const knownReason = (reason: string): MergeConflictReason => MERGE_CONFLICT_REASONS.find(r => r === reason) ?? 'generic'

function mergeFailureReason(error: unknown): MergeConflictReason {
  const code = error instanceof ApiError ? error.json?.code : undefined
  return knownReason(typeof code === 'string' ? (/^gear_merge_(.+)$/.exec(code)?.[1] ?? '') : '')
}

export function RuleList({ rules }: { rules: readonly GearMergeRuleRef[] }) {
  const { t } = useTranslation()
  return (
    <>
      <ul className="mt-1 list-disc pl-5">
        {rules.map(rule => (
          <li key={rule.id}>{rule.name}</li>
        ))}
      </ul>
      <Link to={RULES_PATH} className="mt-1 inline-block text-accent-DEFAULT hover:underline">
        {t('gearPages.merge.openRules')}
      </Link>
    </>
  )
}

const alertClass =
  'space-y-1 rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-sm text-rose-800 dark:border-rose-800 dark:bg-rose-950/30 dark:text-rose-200'

/** Shows what a merge outside the workshop journal does and runs exactly that after a confirmation. */
export function DirectMergeDialog({
  sourceId,
  primaryId,
  onClose,
  onMerged,
}: {
  sourceId: string
  primaryId: string
  onClose: () => void
  onMerged: (revokedRules: readonly GearMergeRuleRef[]) => void
}) {
  const { t } = useTranslation()
  const titleId = useId()
  const client = useQueryClient()
  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['gear-merge-preview', primaryId, sourceId],
    queryFn: () => previewGearMerge(primaryId, sourceId),
    retry: false,
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
  })
  const names = useMergeNames(data)
  const merge = useMutation({ mutationFn: (digest: string) => mergeGear(primaryId, sourceId, digest), retry: false })
  const preview = isFetching || isError ? undefined : data
  const title = names ? t('gearPages.merge.title', { ...names }) : t('gearPages.merge.comparison')

  async function confirm(digest: string) {
    try {
      const result = await merge.mutateAsync(digest)
      // The merge also points rules at the remaining item.
      void invalidateAfterGearChange(client)
      void client.invalidateQueries({ queryKey: ['automation-rules'] })
      onMerged(result.revoked_delivery_rules)
    } catch {
      // The items may have changed; the message stays above the new preview.
      void refetch()
    }
  }

  return (
    <ModalShell
      onClose={merge.isPending ? () => {} : onClose}
      ariaLabelledBy={titleId}
      maxWidth="max-w-2xl"
      className="mx-3 flex max-h-[90dvh] w-full flex-col overflow-hidden p-0"
    >
      <h2 id={titleId} className="px-4 pt-4 text-lg font-semibold wrap-anywhere sm:px-6 sm:pt-6">
        {title}
      </h2>
      <div className="min-h-0 space-y-4 overflow-y-auto px-4 py-4 sm:px-6">
        {merge.isError && (
          <p role="alert" className={alertClass}>
            {t(`gearPages.merge.conflict.${mergeFailureReason(merge.error)}`)}
          </p>
        )}
        {isFetching && (
          <p role="status" className={`flex items-center gap-2 ${mutedClass}`}>
            <Spinner className="shrink-0" />
            {t('workshop.changes.preview.loading')}
          </p>
        )}
        {isError && !isFetching && (
          <p role="alert" className={alertClass}>
            {t(`gearPages.merge.conflict.${mergeFailureReason(error)}`)}
          </p>
        )}
        {preview && names && (
          <>
            {preview.conflicts.length > 0 && (
              <div role="alert" className={alertClass}>
                <p className="font-medium">{t('gearPages.merge.blocked')}</p>
                {preview.conflicts.map(reason => (
                  <p key={reason}>{t(`gearPages.merge.conflict.${knownReason(reason)}`)}</p>
                ))}
                {!!preview.conflictingRules?.length && <RuleList rules={preview.conflictingRules} />}
              </div>
            )}
            <MergeComparison summary={preview} names={names} />
            {preview.revokedDeliveryRules.length > 0 && (
              <div className="text-sm">
                {t('gearPages.merge.revokesDelivery', { count: preview.revokedDeliveryRules.length })}
                <RuleList rules={preview.revokedDeliveryRules} />
              </div>
            )}
          </>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-neutral-200 px-4 py-3 sm:px-6 dark:border-neutral-800">
        <PrimaryAction
          hidden={!preview}
          problem={!preview || preview.digest ? undefined : t('gearPages.merge.settleFirst')}
          busy={merge.isPending && title}
          label={title}
          onAction={() => preview?.digest && void confirm(preview.digest)}
        >
          <button type="button" className={secondaryClass} disabled={merge.isPending} onClick={onClose}>
            {t('common.cancel')}
          </button>
        </PrimaryAction>
        {isError && !isFetching && (
          <button type="button" className={primaryClass} onClick={() => void refetch()}>
            {t('common.retry')}
          </button>
        )}
      </div>
    </ModalShell>
  )
}
