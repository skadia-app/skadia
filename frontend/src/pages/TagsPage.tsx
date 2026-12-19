import { TagForm } from './tags/TagForm'
import { DeleteTagModal } from './tags/DeleteTagModal'
import { MergeTagsModal } from './tags/MergeTagsModal'
import { TagActivitiesPanel } from './tags/TagActivitiesPanel'
import { Fragment, useRef, useEffect, useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchTags, deleteOrphanTag, seedDefaultTags } from '@/api/tags'
import { getTagBadgeStyle } from '@/lib/tagUtils'
import { displayTagName } from '@/lib/i18nDisplay'
import { useModal } from '@/lib/modal'

const knownTagCategoryKeys = new Set(['custom', 'system', 'weather', 'standort', 'orphan'])

function tagCategoryKey(category?: string | null): string {
  if (!category) return 'custom'
  return knownTagCategoryKeys.has(category) ? category : 'unknown'
}

export default function TagsPage() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const location = useLocation()
  const [showForm, setShowForm] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)
  // Track whether the current editingId came from a URL ?edit= param (needs auto-scroll)
  const [urlEditId, setUrlEditId] = useState<string | null>(null)
  const editFormRef = useRef<HTMLDivElement>(null)

  // Open edit form when navigated to with ?edit=<tagId>
  useEffect(() => {
    const params = new URLSearchParams(location.search)
    const editId = params.get('edit')
    if (editId) {
      setEditingId(editId)
      setUrlEditId(editId)
      setShowForm(false)
    }
  }, [location.search])

  const [expandedActivitiesId, setExpandedActivitiesId] = useState<string | null>(null)

  // Scroll to the edit form after it becomes visible (tags loaded + editingId set via URL).
  // No dependency array: runs after every render so it catches the moment editFormRef becomes
  // available (after the tags query resolves and the form div is mounted in the DOM).
  // The setUrlEditId(null) guard ensures it only scrolls once.
  useEffect(() => {
    if (urlEditId && editingId === urlEditId && editFormRef.current) {
      editFormRef.current.scrollIntoView({ behavior: 'smooth', block: 'start' })
      setUrlEditId(null)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  })

  const { openModal } = useModal()

  // --- Merge state ---
  const [mergeSourceId, setMergeSourceId] = useState<string>('')
  const [mergeTargetId, setMergeTargetId] = useState<string>('')
  const [mergePreviewOpen, setMergePreviewOpen] = useState(false)
  const [mergeSuccess, setMergeSuccess] = useState<string | null>(null)

  const { data: tags, isLoading } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
  })

  const deleteOrphanMut = useMutation({
    mutationFn: (name: string) => deleteOrphanTag(name),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      queryClient.invalidateQueries({ queryKey: ['activities-infinite'] })
      queryClient.invalidateQueries({ queryKey: ['activity'] })
    },
  })

  // Auto-seed default tags on first load (creates Rundtour, weather tags etc.)
  const hasSeed = useRef(false)
  useEffect(() => {
    if (hasSeed.current) return
    hasSeed.current = true
    seedDefaultTags()
      .then(() => {
        queryClient.invalidateQueries({ queryKey: ['tags'] })
      })
      .catch(() => {
        /* ignore */
      })
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('tagsPage.loading')}</div>
  }

  const allTags = tags ?? []
  const categoryLabel = (category?: string | null) => t(`tagsPage.categories.${tagCategoryKey(category)}`)
  const tagToDelete = deleteConfirmId ? allTags.find(tag => tag.id === deleteConfirmId) : undefined
  const mergeSrc = mergeSourceId ? allTags.find(tag => tag.id === mergeSourceId) : undefined
  const mergeTgt = mergeTargetId ? allTags.find(tag => tag.id === mergeTargetId) : undefined

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-3">
          <Link
            to="/workshop"
            className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
          >
            {t('tagsPage.backToWorkshop')}
          </Link>
          <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('tagsPage.title')}</h1>
        </div>
        <div className="flex items-center gap-3">
          <Link
            to="/workshop/rules?new=1"
            className="px-4 py-2 rounded-lg text-sm font-medium text-accent-DEFAULT border border-accent-DEFAULT hover:bg-accent-DEFAULT/10 dark:hover:bg-accent-DEFAULT/15 transition-colors"
          >
            {t('tagsPage.createRule')}
          </Link>
          <button
            onClick={() => {
              setShowForm(true)
              setEditingId(null)
            }}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors cursor-pointer"
          >
            {t('tagsPage.createTag')}
          </button>
        </div>
      </div>

      {/* Create form */}
      {showForm && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">{t('tagsPage.newTag')}</h2>
          <TagForm
            key="new"
            onSave={() => {
              setShowForm(false)
              setEditingId(null)
            }}
            onCancel={() => {
              setShowForm(false)
              setEditingId(null)
            }}
          />
        </div>
      )}

      {/* Tags list */}
      {allTags.filter(t => t.category !== 'orphan').length > 0 ? (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
          <table className="w-full text-sm">
            <thead>
              <tr className="bg-neutral-50 dark:bg-neutral-900/50 border-b border-neutral-200 dark:border-neutral-800">
                <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.tag')}
                </th>
                <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.category')}
                </th>
                <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.activities')}
                </th>
                <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.actions')}
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
              {allTags
                .filter(t => t.category !== 'orphan')
                .map(tag => (
                  <Fragment key={tag.id}>
                    <tr
                      className={`group even:bg-neutral-50/50 dark:even:bg-neutral-800/20 ${
                        editingId === tag.id ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15' : ''
                      }`}
                    >
                      <td className="px-4 py-3">
                        <div className="flex items-center gap-2">
                          <span
                            className="inline-block px-2.5 py-1 rounded-full text-xs font-medium"
                            style={getTagBadgeStyle(tag.color || '#f3f4f6')}
                          >
                            {displayTagName(tag, t)}
                          </span>
                          {(tag.has_automation || tag.is_auto) && (
                            <span
                              className="text-xs text-neutral-400 dark:text-neutral-500"
                              title={t('tagsPage.autoAssignedTitle')}
                            >
                              auto
                            </span>
                          )}
                          {tag.lat != null && (
                            <span
                              className="text-xs text-accent-DEFAULT"
                              title={t('tagsPage.locationTitle', {
                                lat: tag.lat?.toFixed(4),
                                lng: tag.lng?.toFixed(4),
                              })}
                            >
                              📍
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="px-4 py-3 text-neutral-500 dark:text-neutral-400">
                        {categoryLabel(tag.category)}
                      </td>
                      <td className="px-4 py-3 text-right tabular-nums">
                        {tag.activity_count > 0 ? (
                          <button
                            onClick={() => setExpandedActivitiesId(expandedActivitiesId === tag.id ? null : tag.id)}
                            className="text-sm text-accent-DEFAULT hover:underline cursor-pointer tabular-nums"
                            title={t('tagsPage.activities.showManage')}
                          >
                            {tag.activity_count}
                          </button>
                        ) : (
                          <span className="text-neutral-700 dark:text-neutral-300">{tag.activity_count}</span>
                        )}
                      </td>
                      <td className="px-4 py-3 text-right">
                        <div className="flex items-center justify-end gap-1.5 opacity-0 group-hover:opacity-100 transition-opacity">
                          <button
                            type="button"
                            onClick={() => {
                              setShowForm(false)
                              setEditingId(tag.id)
                            }}
                            className="p-1.5 rounded-md text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
                            title={t('tagsPage.edit')}
                          >
                            <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                              <path d="M2.695 14.763l-1.262 3.154a.5.5 0 00.65.65l3.155-1.262a4 4 0 001.343-.885L17.5 5.5a2.121 2.121 0 00-3-3L3.58 13.42a4 4 0 00-.885 1.343z" />
                            </svg>
                          </button>
                          <Link
                            to={`/workshop/rules?new=1&tag_id=${encodeURIComponent(tag.id)}&tag_name=${encodeURIComponent(tag.name)}`}
                            className="p-1.5 rounded-md text-neutral-400 hover:text-accent-DEFAULT hover:bg-accent-DEFAULT/10 dark:hover:bg-accent-DEFAULT/15 transition-colors"
                            title={t('tagsPage.createRule')}
                          >
                            <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                              <path
                                fillRule="evenodd"
                                d="M3.25 3A2.25 2.25 0 001 5.25v9.5A2.25 2.25 0 003.25 17h9.5A2.25 2.25 0 0015 14.75v-9.5A2.25 2.25 0 0012.75 3h-9.5zM4 5.25a.75.75 0 01.75-.75h6.5a.75.75 0 01.75.75v.5a.75.75 0 01-.75.75h-6.5A.75.75 0 014 5.75v-.5zm0 3a.75.75 0 01.75-.75h6.5a.75.75 0 01.75.75v.5a.75.75 0 01-.75.75h-6.5A.75.75 0 014 8.75v-.5zm.75 2.25a.75.75 0 00-.75.75v.5c0 .414.336.75.75.75h3.5a.75.75 0 00.75-.75v-.5a.75.75 0 00-.75-.75h-3.5z"
                                clipRule="evenodd"
                              />
                              <path d="M 16.5 9.5a3.5 3.5 0 11-7 0 3.5 3.5 0 017 0zm-3-1.75a.5.5 0 00-1 0v1.25H11.25a.5.5 0 000 1H12.5v1.25a.5.5 0 001 0V10h1.25a.5.5 0 000-1H13.5V7.75z" />
                            </svg>
                          </Link>
                          {!tag.is_system && (
                            <button
                              type="button"
                              onClick={() => setDeleteConfirmId(tag.id)}
                              className="p-1.5 rounded-md text-neutral-400 hover:text-red-600 dark:hover:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
                              title={t('tagsPage.delete')}
                            >
                              <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                                <path
                                  fillRule="evenodd"
                                  d="M8.75 1A2.75 2.75 0 006 3.75v.443c-.795.077-1.584.176-2.365.298a.75.75 0 10.23 1.482l.149-.022.841 10.518A2.75 2.75 0 007.596 19h4.807a2.75 2.75 0 002.742-2.53l.841-10.519.149.023a.75.75 0 00.23-1.482A41.03 41.03 0 0014 4.193V3.75A2.75 2.75 0 0011.25 1h-2.5zM10 4c.84 0 1.673.025 2.5.075V3.75c0-.69-.56-1.25-1.25-1.25h-2.5c-.69 0-1.25.56-1.25 1.25v.325C8.327 4.025 9.16 4 10 4zM8.58 7.72a.75.75 0 00-1.5.06l.3 7.5a.75.75 0 101.5-.06l-.3-7.5zm4.34.06a.75.75 0 10-1.5-.06l-.3 7.5a.75.75 0 101.5.06l.3-7.5z"
                                  clipRule="evenodd"
                                />
                              </svg>
                            </button>
                          )}
                        </div>
                      </td>
                    </tr>
                    {(expandedActivitiesId === tag.id || editingId === tag.id) && (
                      <TagActivitiesPanel tag={tag} onClose={() => setExpandedActivitiesId(null)} />
                    )}
                  </Fragment>
                ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="text-center py-16 text-neutral-400">{t('tagsPage.empty')}</div>
      )}

      {/* Full edit form below table (single keyed editor instance) */}
      {editingId !== null &&
        (() => {
          const editingTag = allTags.find(tag => tag.id === editingId)
          if (!editingTag) return null
          return (
            <div ref={editFormRef} className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
              <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">
                {t('tagsPage.editTagPrefix')}{' '}
                <span style={{ color: editingTag.color }}>{displayTagName(editingTag, t)}</span>
              </h2>
              <TagForm
                key={editingTag.id}
                tag={editingTag}
                onSave={() => setEditingId(null)}
                onCancel={() => setEditingId(null)}
              />
            </div>
          )
        })()}

      {/* Merge tags */}
      {allTags.length >= 2 && (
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
                onChange={e => {
                  setMergeSourceId(e.target.value)
                  setMergeSuccess(null)
                }}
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
                onChange={e => {
                  setMergeTargetId(e.target.value)
                  setMergeSuccess(null)
                }}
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
            onClick={() => {
              if (!mergeSourceId || !mergeTargetId) return
              setMergeSuccess(null)
              setMergePreviewOpen(true)
            }}
            disabled={!mergeSourceId || !mergeTargetId || mergeSourceId === mergeTargetId}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {t('tagsPage.merge.merge')}
          </button>
        </div>
      )}
      {/* Orphan tags: tag names in activities but not in tags table */}
      {allTags.filter(t => t.category === 'orphan').length > 0 && (
        <div className="border border-amber-200 dark:border-amber-800 rounded-xl p-6 space-y-4">
          <div>
            <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
              {t('tagsPage.orphans.title')}
            </h2>
            <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('tagsPage.orphans.description')}</p>
          </div>
          <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
            <table className="w-full text-sm">
              <thead>
                <tr className="bg-neutral-50 dark:bg-neutral-900/50 border-b border-neutral-200 dark:border-neutral-800">
                  <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                    {t('tagsPage.table.tag')}
                  </th>
                  <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                    {t('tagsPage.table.activities')}
                  </th>
                  <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                    {t('tagsPage.table.actions')}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
                {allTags
                  .filter(t => t.category === 'orphan')
                  .map(tag => (
                    <tr key={`orphan-${tag.name}`} className="group even:bg-neutral-50/50 dark:even:bg-neutral-800/20">
                      <td className="px-4 py-3">
                        <span
                          className="inline-block px-2.5 py-1 rounded-full text-xs font-medium"
                          style={{ backgroundColor: '#9CA3AF', color: '#FFFFFF' }}
                        >
                          {displayTagName(tag, t)}
                        </span>
                      </td>
                      <td className="px-4 py-3 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                        {tag.activity_count}
                      </td>
                      <td className="px-4 py-3 text-right">
                        <div className="flex items-center justify-end gap-1.5 opacity-0 group-hover:opacity-100 transition-opacity">
                          <button
                            onClick={() => deleteOrphanMut.mutate(tag.name)}
                            disabled={deleteOrphanMut.isPending}
                            className="px-2.5 py-1 rounded-md text-xs font-medium text-red-600 dark:text-red-400 border border-red-200 dark:border-red-800 hover:bg-red-50 dark:hover:bg-red-950/30 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
                            title={t('tagsPage.orphans.removeFromAll')}
                          >
                            {t('tagsPage.remove')}
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Merge preview modal */}
      {mergePreviewOpen && mergeSrc && mergeTgt && (
        <MergeTagsModal
          sourceTag={mergeSrc}
          targetTag={mergeTgt}
          onClose={() => setMergePreviewOpen(false)}
          onMerged={survivingTag => {
            setMergePreviewOpen(false)
            setMergeSuccess(t('tagsPage.merge.success', { tag: displayTagName(survivingTag, t) }))
            setMergeSourceId('')
            setMergeTargetId('')
          }}
          onUnexpectedError={err => {
            const msg = err instanceof Error ? err.message : t('tagsPage.unknownError')
            setMergePreviewOpen(false)
            openModal({
              title: t('tagsPage.merge.failedTitle'),
              message: t('tagsPage.form.error', { message: msg }),
              buttons: [{ label: t('common.confirm'), variant: 'default', onClick: () => {} }],
            })
            setMergeSuccess(null)
          }}
        />
      )}

      {/* Delete confirm dialog */}
      {tagToDelete && <DeleteTagModal tag={tagToDelete} onClose={() => setDeleteConfirmId(null)} />}
    </div>
  )
}
