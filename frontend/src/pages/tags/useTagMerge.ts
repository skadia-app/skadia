import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { Tag } from '@/api/tags'
import { displayTagName } from '@/lib/i18nDisplay'
import { useModal } from '@/lib/modal'

export function useTagMerge(tags: Tag[]) {
  const { t } = useTranslation()
  const { openModal } = useModal()
  const [mergeSourceId, setMergeSourceId] = useState('')
  const [mergeTargetId, setMergeTargetId] = useState('')
  const [mergePreviewOpen, setMergePreviewOpen] = useState(false)
  const [mergeSuccess, setMergeSuccess] = useState<string | null>(null)
  const mergeSrc = mergeSourceId ? tags.find(tag => tag.id === mergeSourceId) : undefined
  const mergeTgt = mergeTargetId ? tags.find(tag => tag.id === mergeTargetId) : undefined

  function selectSource(id: string) {
    setMergeSourceId(id)
    setMergeSuccess(null)
  }

  function selectTarget(id: string) {
    setMergeTargetId(id)
    setMergeSuccess(null)
  }

  function openPreview() {
    if (!mergeSourceId || !mergeTargetId) return
    setMergeSuccess(null)
    setMergePreviewOpen(true)
  }

  function onMerged(survivingTag: Tag) {
    setMergePreviewOpen(false)
    setMergeSuccess(t('tagsPage.merge.success', { tag: displayTagName(survivingTag, t) }))
    setMergeSourceId('')
    setMergeTargetId('')
  }

  function onUnexpectedError(err: unknown) {
    const msg = err instanceof Error ? err.message : t('tagsPage.unknownError')
    setMergePreviewOpen(false)
    openModal({
      title: t('tagsPage.merge.failedTitle'),
      message: t('tagsPage.form.error', { message: msg }),
      buttons: [{ label: t('common.confirm'), variant: 'default', onClick: () => {} }],
    })
    setMergeSuccess(null)
  }

  return {
    mergeSourceId,
    mergeTargetId,
    mergeSrc,
    mergeTgt,
    mergeSuccess,
    selectSource,
    selectTarget,
    openPreview,
    preview:
      mergePreviewOpen && mergeSrc && mergeTgt
        ? {
            sourceTag: mergeSrc,
            targetTag: mergeTgt,
            onClose: () => setMergePreviewOpen(false),
            onMerged,
            onUnexpectedError,
          }
        : null,
  }
}

export type TagMergeState = ReturnType<typeof useTagMerge>
