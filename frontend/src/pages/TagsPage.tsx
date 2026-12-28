import { useRef, useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Link, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { TagListStatus } from '@/components/TagListStatus'
import { useTagList } from '@/hooks/useTagList'
import { seedDefaultTags, type Tag } from '@/api/tags'
import { displayTagName } from '@/lib/i18nDisplay'
import { TagsTable } from './tags/TagsTable'
import { OrphanTagsSection } from './tags/OrphanTagsSection'
import { TagForm } from './tags/TagForm'
import { DeleteTagModal } from './tags/DeleteTagModal'
import { MergeTagsModal } from './tags/MergeTagsModal'
import { TagMergeSection } from './tags/TagMergeSection'
import { useTagMerge } from './tags/useTagMerge'

export default function TagsPage() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const location = useLocation()
  const [showForm, setShowForm] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)
  const [editingActivitiesClosed, setEditingActivitiesClosed] = useState(false)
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
      setEditingActivitiesClosed(false)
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

  const { tags: allTags, completeList: tags, isFetching, status } = useTagList()

  // Auto-seed default tags on first load (creates Rundtour, weather tags etc.)
  const hasSeed = useRef(false)
  const [seededTags, setSeededTags] = useState<Tag[] | null>(null)
  useEffect(() => {
    if (hasSeed.current) return
    hasSeed.current = true
    seedDefaultTags()
      .then(setSeededTags)
      .catch(() => {
        /* ignore */
      })
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Counting for the list is expensive: load it again only if seeding left it different.
  // Compared once the first load is done, which may have started before the seeding.
  useEffect(() => {
    if (!seededTags || !tags || isFetching) return
    setSeededTags(null)
    if (JSON.stringify(seededTags) !== JSON.stringify(tags)) queryClient.invalidateQueries({ queryKey: ['tags'] })
  }, [seededTags, tags, isFetching, queryClient])

  function closeActivities(id: string) {
    setExpandedActivitiesId(current => (current === id ? null : current))
    if (editingId === id) setEditingActivitiesClosed(true)
  }

  const merge = useTagMerge(allTags)

  if (!tags && !allTags.length) {
    return (
      <div className="flex items-center justify-center h-64 text-neutral-500 dark:text-neutral-400">
        <TagListStatus status={status} />
      </div>
    )
  }

  const tagToDelete = deleteConfirmId ? allTags.find(tag => tag.id === deleteConfirmId) : undefined
  const editingTag = editingId !== null ? allTags.find(tag => tag.id === editingId) : undefined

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

      <TagListStatus status={status} />
      <TagsTable
        tags={allTags}
        editingId={editingId}
        editingActivitiesClosed={editingActivitiesClosed}
        expandedActivitiesId={expandedActivitiesId}
        onEdit={id => {
          setShowForm(false)
          setEditingId(id)
          setEditingActivitiesClosed(false)
        }}
        onDelete={setDeleteConfirmId}
        onToggleActivities={id => {
          if (expandedActivitiesId === id || (editingId === id && !editingActivitiesClosed)) {
            closeActivities(id)
          } else {
            setExpandedActivitiesId(id)
          }
        }}
        onCloseActivities={closeActivities}
      />

      {/* A single keyed editor prevents draft state leaking between tags. */}
      {editingTag && (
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
      )}

      <TagMergeSection tags={allTags} merge={merge} />
      <OrphanTagsSection tags={allTags} />

      {/* Merge preview modal */}
      {merge.preview && <MergeTagsModal {...merge.preview} />}

      {/* Delete confirm dialog */}
      {tagToDelete && <DeleteTagModal tag={tagToDelete} onClose={() => setDeleteConfirmId(null)} />}
    </div>
  )
}
