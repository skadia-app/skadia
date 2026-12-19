import { TagsTable } from './tags/TagsTable'
import { OrphanTagsSection } from './tags/OrphanTagsSection'
import { TagForm } from './tags/TagForm'
import { DeleteTagModal } from './tags/DeleteTagModal'
import { MergeTagsModal } from './tags/MergeTagsModal'
import { useRef, useEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchTags, seedDefaultTags } from '@/api/tags'
import { displayTagName } from '@/lib/i18nDisplay'
import { useModal } from '@/lib/modal'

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

      <TagsTable
        tags={allTags}
        editingId={editingId}
        expandedActivitiesId={expandedActivitiesId}
        onEdit={id => {
          setShowForm(false)
          setEditingId(id)
        }}
        onDelete={setDeleteConfirmId}
        onToggleActivities={id => setExpandedActivitiesId(expandedActivitiesId === id ? null : id)}
        onCloseActivities={() => setExpandedActivitiesId(null)}
      />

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
      <OrphanTagsSection tags={allTags} />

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
