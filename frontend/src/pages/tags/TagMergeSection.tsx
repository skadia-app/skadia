import { useTranslation } from 'react-i18next'
import type { Tag } from '@/api/tags'
import { displayTagName } from '@/lib/i18nDisplay'
import type { TagMergeState } from './useTagMerge'

export function TagMergeSection({ tags: allTags, merge }: { tags: Tag[]; merge: TagMergeState }) {
  const { t } = useTranslation()
  const { mergeSourceId, mergeTargetId, mergeSrc, mergeTgt, mergeSuccess, selectSource, selectTarget, openPreview } =
    merge
  if (allTags.length < 2) return null
  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
      <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('tagsPage.merge.title')}</h2>
      <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tagsPage.merge.description')}</p>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="block text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-1">
            {t('tagsPage.merge.sourceLabel')}
          </label>
          <select
            aria-label={t('tagsPage.merge.sourceLabel')}
            value={mergeSourceId}
            onChange={e => selectSource(e.target.value)}
            className="w-full px-2.5 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
          >
            <option value="">{t('tagsPage.merge.chooseSource')}</option>
            {allTags
              .filter(tag => tag.category !== 'orphan' && !tag.is_system && tag.id !== mergeTargetId)
              .map(tag => (
                <option key={tag.id} value={tag.id}>
                  {displayTagName(tag, t)}
                </option>
              ))}
          </select>
          <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-1">{t('tagsPage.merge.systemHint')}</p>
        </div>
        <div>
          <label className="block text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-1">
            {t('tagsPage.merge.targetLabel')}
          </label>
          <select
            aria-label={t('tagsPage.merge.targetLabel')}
            value={mergeTargetId}
            onChange={e => selectTarget(e.target.value)}
            className="w-full px-2.5 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
          >
            <option value="">{t('tagsPage.merge.chooseTarget')}</option>
            {allTags
              .filter(tag => tag.category !== 'orphan' && tag.id !== mergeSourceId)
              .map(tag => (
                <option key={tag.id} value={tag.id}>
                  {displayTagName(tag, t)}
                </option>
              ))}
          </select>
        </div>
      </div>

      {mergeSrc && mergeTgt && (
        <div className="rounded-lg bg-amber-50 dark:bg-amber-950/30 border border-amber-200 dark:border-amber-800 px-4 py-3 text-sm text-amber-800 dark:text-amber-200">
          {t('tagsPage.merge.previewPrefix')}{' '}
          <span className="font-semibold" style={{ color: mergeSrc.color }}>
            {displayTagName(mergeSrc, t)}
          </span>{' '}
          {t('tagsPage.merge.previewMiddle')}{' '}
          <span className="font-semibold" style={{ color: mergeTgt.color }}>
            {displayTagName(mergeTgt, t)}
          </span>{' '}
          {t('tagsPage.merge.previewAssigned')}{' '}
          <span className="font-semibold" style={{ color: mergeSrc.color }}>
            {displayTagName(mergeSrc, t)}
          </span>{' '}
          {t('tagsPage.merge.previewDeleted')}
        </div>
      )}

      {mergeSuccess && <p className="text-sm text-emerald-600 dark:text-emerald-400">{mergeSuccess}</p>}

      <button
        type="button"
        onClick={openPreview}
        disabled={!mergeSourceId || !mergeTargetId || mergeSourceId === mergeTargetId}
        className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
      >
        {t('tagsPage.merge.merge')}
      </button>
    </div>
  )
}
