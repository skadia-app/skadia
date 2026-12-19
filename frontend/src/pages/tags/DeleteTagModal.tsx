import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { deleteTag, getTagDeleteImpact, type Tag } from '@/api/tags'
import { ModalShell } from '@/components/ui/ModalShell'
import { getTagBadgeStyle } from '@/lib/tagUtils'
import { displayTagName } from '@/lib/i18nDisplay'
import { invalidateTagLifecycleQueries } from './invalidateTagLifecycleQueries'

export function DeleteTagModal({ tag, onClose }: { tag: Tag; onClose: () => void }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()

  const deleteImpactQuery = useQuery({
    queryKey: ['tag-delete-impact', tag.id],
    queryFn: () => getTagDeleteImpact(tag.id),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
  })

  const deleteMut = useMutation({
    mutationFn: deleteTag,
    onSuccess: () => {
      invalidateTagLifecycleQueries(queryClient)
      onClose()
    },
  })

  const impact = deleteImpactQuery.isSuccess ? deleteImpactQuery.data : undefined
  const isImpactLoading = deleteImpactQuery.isLoading || deleteImpactQuery.isFetching
  const canConfirmDelete = deleteImpactQuery.isSuccess && !deleteImpactQuery.isFetching && !deleteMut.isPending
  const handleClose = () => {
    if (!deleteMut.isPending) onClose()
  }

  return (
    <ModalShell
      ariaLabel={t('tagsPage.deleteDialog.title')}
      onClose={handleClose}
      maxWidth="max-w-md"
      className="flex flex-col max-h-[90dvh] w-[calc(100vw-2rem)] mx-4 gap-4"
    >
      <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 shrink-0">
        {t('tagsPage.deleteDialog.title')}
      </h3>

      <div className="min-h-0 flex-1 overflow-y-auto space-y-4">
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('tagsPage.deleteDialog.confirmPrefix')}{' '}
          <span
            className="inline-block px-2 py-0.5 rounded-full text-xs font-medium"
            style={getTagBadgeStyle(tag.color || '#f3f4f6')}
          >
            {displayTagName(tag, t)}
          </span>{' '}
          {t('tagsPage.deleteDialog.confirmSuffix')}
        </p>

        {isImpactLoading && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tagsPage.deleteDialog.loadingImpact')}</p>
        )}

        {deleteImpactQuery.isError && !deleteImpactQuery.isFetching && (
          <div
            role="alert"
            className="rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200 flex items-center justify-between gap-3"
          >
            <span>{t('tagsPage.deleteDialog.impactError')}</span>
            <button
              type="button"
              onClick={() => void deleteImpactQuery.refetch()}
              className="px-2.5 py-1 rounded-md text-xs font-medium border border-red-300 dark:border-red-700 hover:bg-red-100 dark:hover:bg-red-900/40 transition-colors cursor-pointer shrink-0"
            >
              {t('common.retry')}
            </button>
          </div>
        )}

        {impact && !deleteImpactQuery.isFetching && (
          <div className="space-y-2 text-sm">
            <ul className="space-y-1 text-neutral-700 dark:text-neutral-300">
              {impact.activity_assignments > 0 && (
                <li>{t('tagsPage.deleteDialog.impactAssignments', { count: impact.activity_assignments })}</li>
              )}
              {impact.has_zone && <li>{t('tagsPage.deleteDialog.impactZone')}</li>}
              {impact.route_links > 0 && (
                <li>{t('tagsPage.deleteDialog.impactRoutes', { count: impact.route_links })}</li>
              )}
              {impact.removal_history > 0 && (
                <li>{t('tagsPage.deleteDialog.impactRemovals', { count: impact.removal_history })}</li>
              )}
            </ul>
            {impact.automation_rule_refs > 0 && (
              <p
                role="alert"
                className="rounded-lg border px-3 py-2 bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
              >
                {t('tagsPage.deleteDialog.impactRulesWarning', { count: impact.automation_rule_refs })}
              </p>
            )}
          </div>
        )}

        {deleteMut.isError && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {deleteMut.error instanceof Error ? deleteMut.error.message : t('tagsPage.deleteDialog.deleteFailed')}
          </p>
        )}
      </div>

      <div className="flex items-center justify-end gap-3 shrink-0">
        <button
          type="button"
          onClick={handleClose}
          disabled={deleteMut.isPending}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onClick={() => deleteMut.mutate(tag.id)}
          disabled={!canConfirmDelete}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-red-600 hover:bg-red-700 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {deleteMut.isPending ? t('tagsPage.deleteDialog.deleting') : t('tagsPage.delete')}
        </button>
      </div>
    </ModalShell>
  )
}
