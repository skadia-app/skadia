import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getTagMergePreview, mergeTags, type Tag, type TagMergeConflictResult } from '@/api/tags'
import { ModalShell } from '@/components/ui/ModalShell'
import { getTagBadgeStyle } from '@/lib/tagUtils'
import { displayTagName } from '@/lib/i18nDisplay'
import { invalidateTagLifecycleQueries } from '@/lib/tagInvalidation'

export function MergeTagsModal({
  sourceTag,
  targetTag,
  onClose,
  onMerged,
  onUnexpectedError,
}: {
  sourceTag: Tag
  targetTag: Tag
  onClose: () => void
  onMerged: (survivingTag: Tag) => void
  onUnexpectedError: (err: unknown) => void
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [mergeConflict, setMergeConflict] = useState<TagMergeConflictResult | null>(null)

  const mergePreviewQuery = useQuery({
    queryKey: ['tag-merge-preview', targetTag.id, sourceTag.id],
    queryFn: () => getTagMergePreview(targetTag.id, sourceTag.id),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
  })

  const mergeMut = useMutation({
    mutationFn: ({ targetId, sourceId }: { targetId: string; sourceId: string }) => mergeTags(targetId, sourceId),
    onSuccess: result => {
      if (result && 'status' in result && result.status === 'conflict') {
        setMergeConflict(result)
        void mergePreviewQuery.refetch()
        return
      }
      const survivingTag = result as Tag
      invalidateTagLifecycleQueries(queryClient)
      onMerged(survivingTag)
    },
    onError: (err: unknown) => {
      // The tags may be merged all the same: the server also reports what fails afterwards.
      invalidateTagLifecycleQueries(queryClient)
      onUnexpectedError(err)
    },
  })

  const preview = mergePreviewQuery.isSuccess ? mergePreviewQuery.data : undefined
  const blockedReason = mergeConflict?.reason ?? preview?.blocked_reason ?? null
  const conflictingRules =
    (mergeConflict?.conflicting_rules?.length ? mergeConflict.conflicting_rules : preview?.conflicting_rules) ?? []
  const isBlocked = Boolean(blockedReason) || conflictingRules.length > 0
  const isPreviewLoading = mergePreviewQuery.isLoading || mergePreviewQuery.isFetching
  const canConfirmMerge =
    mergePreviewQuery.isSuccess && !mergePreviewQuery.isFetching && !mergeMut.isPending && !isBlocked
  const closeMergeModal = () => {
    if (mergeMut.isPending) return
    onClose()
  }

  return (
    <ModalShell
      ariaLabel={t('tagsPage.merge.modalTitle')}
      onClose={closeMergeModal}
      maxWidth="max-w-lg"
      className="flex flex-col max-h-[90dvh] w-[calc(100vw-2rem)] mx-4 gap-4"
    >
      <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 shrink-0">
        {t('tagsPage.merge.modalTitle')}
      </h3>

      <div className="min-h-0 flex-1 overflow-y-auto space-y-4">
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('tagsPage.merge.modalIntoPrefix')}{' '}
          <span
            className="inline-block px-2 py-0.5 rounded-full text-xs font-medium"
            style={getTagBadgeStyle(sourceTag.color || '#f3f4f6')}
          >
            {displayTagName(sourceTag, t)}
          </span>{' '}
          {t('tagsPage.merge.modalIntoMiddle')}{' '}
          <span
            className="inline-block px-2 py-0.5 rounded-full text-xs font-medium"
            style={getTagBadgeStyle(targetTag.color || '#f3f4f6')}
          >
            {displayTagName(targetTag, t)}
          </span>
          {t('tagsPage.merge.modalIntoSuffix')}
        </p>

        {isPreviewLoading && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tagsPage.merge.loadingPreview')}</p>
        )}

        {mergePreviewQuery.isError && !mergePreviewQuery.isFetching && (
          <div
            role="alert"
            className="rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200 flex items-center justify-between gap-3"
          >
            <span>{t('tagsPage.merge.previewError')}</span>
            <button
              type="button"
              onClick={() => void mergePreviewQuery.refetch()}
              className="px-2.5 py-1 rounded-md text-xs font-medium border border-red-300 dark:border-red-700 hover:bg-red-100 dark:hover:bg-red-900/40 transition-colors cursor-pointer shrink-0"
            >
              {t('common.retry')}
            </button>
          </div>
        )}

        {preview && !mergePreviewQuery.isFetching && (
          <div className="space-y-3 text-sm">
            <ul className="space-y-1 text-neutral-700 dark:text-neutral-300">
              <li>{t('tagsPage.merge.previewStats.transferable', { count: preview.transferable_assignments })}</li>
              {preview.already_present_assignments > 0 && (
                <li>
                  {t('tagsPage.merge.previewStats.alreadyPresent', { count: preview.already_present_assignments })}
                </li>
              )}
              {preview.route_links > 0 && (
                <li>{t('tagsPage.merge.previewStats.routes', { count: preview.route_links })}</li>
              )}
            </ul>

            {preview.discarded_assignments > 0 && (
              <p
                role="alert"
                className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
              >
                {t('tagsPage.merge.previewStats.discarded', { count: preview.discarded_assignments })}
              </p>
            )}

            {(preview.source_has_zone || preview.target_has_zone) && (
              <p className="rounded-lg border px-3 py-2 text-sm bg-neutral-50 dark:bg-neutral-800/50 border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300">
                {preview.source_has_zone && preview.target_has_zone
                  ? t('tagsPage.merge.zoneNotice.targetKept')
                  : preview.source_has_zone
                    ? t('tagsPage.merge.zoneNotice.sourceMoved')
                    : t('tagsPage.merge.zoneNotice.targetUnaffected')}
              </p>
            )}

            {preview.affected_rules.length > 0 && (
              <div className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200 space-y-1">
                <p>{t('tagsPage.merge.affectedRulesWarning', { count: preview.affected_rules.length })}</p>
                <ul className="list-disc pl-5 space-y-0.5 max-h-48 overflow-y-auto">
                  {preview.affected_rules.map(rule => (
                    <li key={rule.id}>{rule.name}</li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        )}

        {isBlocked && (
          <div
            role="alert"
            className="rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200 space-y-1"
          >
            <p>
              {blockedReason === 'source_is_system'
                ? t('tagsPage.merge.sourceIsSystem')
                : blockedReason === 'source_has_rule' || blockedReason === 'referenced_by_rule'
                  ? t('tagsPage.merge.referencedByRule')
                  : t('tagsPage.merge.ruleConflictBlocked')}
            </p>
            {conflictingRules.length > 0 && (
              <ul className="list-disc pl-5 space-y-0.5 max-h-48 overflow-y-auto">
                {conflictingRules.map(rule => (
                  <li key={rule.id}>
                    <span className="font-medium">{rule.name}</span>:{' '}
                    {t(`tagsPage.merge.conflictReasons.${rule.reason}`, {
                      defaultValue: t('tagsPage.merge.conflictReasons.unknown'),
                    })}
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}
      </div>

      <div className="flex items-center justify-end gap-3 pt-2 shrink-0">
        <button
          type="button"
          onClick={closeMergeModal}
          disabled={mergeMut.isPending}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onClick={() => mergeMut.mutate({ targetId: targetTag.id, sourceId: sourceTag.id })}
          disabled={!canConfirmMerge}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {mergeMut.isPending ? t('tagsPage.merge.merging') : t('tagsPage.merge.confirmMerge')}
        </button>
      </div>
    </ModalShell>
  )
}
