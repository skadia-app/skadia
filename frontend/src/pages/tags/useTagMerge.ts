import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { Tag } from '@/api/tags'
import { displayTagName } from '@/lib/i18nDisplay'
import { useModal } from '@/lib/modal'

export function useTagMerge(tags: Tag[]) {
  const { t } = useTranslation()
  const { openModal } = useModal()
  const [sourceId, setSourceId] = useState('')
  const [targetId, setTargetId] = useState('')
  const [mergePreviewOpen, setMergePreviewOpen] = useState(false)
  const [mergeSuccess, setMergeSuccess] = useState<string | null>(null)
  // A selected tag can disappear: a merge that reports an error may have happened all the same.
  const mergeSrc = sourceId ? tags.find(tag => tag.id === sourceId) : undefined
  const mergeTgt = targetId ? tags.find(tag => tag.id === targetId) : undefined

  function selectSource(id: string) {
    setSourceId(id)
    setMergeSuccess(null)
  }

  function selectTarget(id: string) {
    setTargetId(id)
    setMergeSuccess(null)
  }

  function openPreview() {
    if (!mergeSrc || !mergeTgt) return
    setMergeSuccess(null)
    setMergePreviewOpen(true)
  }

  function onMerged(survivingTag: Tag) {
    setMergePreviewOpen(false)
    setMergeSuccess(t('tagsPage.merge.success', { tag: displayTagName(survivingTag, t) }))
    setSourceId('')
    setTargetId('')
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
    mergeSourceId: mergeSrc?.id ?? '',
    mergeTargetId: mergeTgt?.id ?? '',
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
