import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { LocationTagFields } from '@/components/LocationTagFields'
import { TagListStatus } from '@/components/TagListStatus'
import { CreationErrorNote } from './locationCreation'
import { NewLocationTagDialog } from './NewLocationTagDialog'
import type { useLocationTags } from './useLocationTags'

type DialogProps = ReturnType<typeof useLocationTags>['dialogs']

function DropLocationDialog({
  pick,
  confirmDrop,
  cancelDrop,
}: Pick<DialogProps, 'confirmDrop' | 'cancelDrop'> & { pick: NonNullable<DialogProps['newLocationPick']> }) {
  const { t } = useTranslation()

  const [dropNameInput, setDropNameInput] = useState(pick.name)
  const [dropColorInput, setDropColorInput] = useState(pick.color)
  const [error, setError] = useState(pick.error ?? null)
  const [saving, setSaving] = useState(false)
  // Once the tag exists, name and color are settled and only the assignment is repeated.
  const created = pick.createdTagID !== undefined
  const nameRef = useRef<HTMLInputElement>(null)
  const submitRef = useRef<HTMLButtonElement>(null)
  // The fields were disabled while saving, which drops the focus.
  useEffect(() => {
    if (error && !saving) (created ? submitRef : nameRef).current?.focus()
  }, [error, saving, created])
  async function handleDropConfirm() {
    if (!dropNameInput.trim()) return
    setSaving(true)
    setError(null)
    setError(await confirmDrop(dropNameInput, dropColorInput))
    setSaving(false)
  }
  return (
    <div className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 z-50 w-72 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl p-4 space-y-3">
      <div className="flex items-center justify-between">
        <span className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">
          {t('map.locationTags.newLocation')}
        </span>
        <button
          onClick={cancelDrop}
          disabled={saving}
          aria-label={t('common.close')}
          className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
        >
          <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
            <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
          </svg>
        </button>
      </div>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {t('map.locationTags.assignmentCount', { count: pick.activityIDs.length })}
      </p>
      <LocationTagFields
        name={dropNameInput}
        color={dropColorInput}
        onNameChange={value => {
          setDropNameInput(value)
          if (error === 'conflict') setError(null)
        }}
        onColorChange={setDropColorInput}
        disabled={saving || created}
        inputRef={nameRef}
        nameError={error === 'conflict' ? t('map.locationMenu.tagConflict') : undefined}
        placeholder={t('map.locationTags.locationNamePlaceholder')}
        autoFocus
        onEnter={() => void handleDropConfirm()}
      />
      <CreationErrorNote error={error} count={pick.activityIDs.length} />
      <button
        ref={submitRef}
        onClick={() => void handleDropConfirm()}
        disabled={saving || !dropNameInput.trim()}
        className="w-full py-1.5 text-xs font-medium rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
      >
        {saving ? t('common.saving') : created ? t('common.retry') : t('map.locationTags.createAndAssign')}
      </button>
    </div>
  )
}

export function LocationDialogs({
  newTag,
  tagListStatus,
  partial,
  newLocationPick,
  confirmDrop,
  cancelDrop,
  tagMergeDialog,
  cancelMerge,
  mergeTagMutation,
}: DialogProps) {
  const { t } = useTranslation()
  return (
    <>
      {newTag && <NewLocationTagDialog {...newTag} tagListStatus={tagListStatus} />}
      {!newTag && partial && (
        <div className="absolute left-1/2 top-1/4 w-max max-w-[90%] -translate-x-1/2 -translate-y-1/2 z-10 rounded-lg bg-white dark:bg-neutral-900 px-3 py-2 shadow-lg">
          <TagListStatus status={tagListStatus} />
        </div>
      )}
      {newLocationPick?.dropLngLat && (
        <DropLocationDialog
          key={newLocationPick.id}
          pick={newLocationPick}
          confirmDrop={confirmDrop}
          cancelDrop={cancelDrop}
        />
      )}

      {/* Drag-to-merge confirmation dialog */}
      {tagMergeDialog && (
        <div
          role="dialog"
          aria-modal="true"
          className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 z-50 w-80 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl p-4 space-y-3"
        >
          <div className="flex items-center justify-between">
            <span className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">
              {t('map.locationTags.mergeTitle')}
            </span>
            <button
              onClick={cancelMerge}
              className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer"
            >
              <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
              </svg>
            </button>
          </div>
          <p className="text-xs text-neutral-600 dark:text-neutral-300 leading-relaxed">
            {t('map.locationTags.tagLabel')}{' '}
            <span className="font-semibold" style={{ color: tagMergeDialog.draggedTag.color }}>
              {tagMergeDialog.draggedTag.name}
            </span>{' '}
            {t('map.locationTags.mergeWith')}{' '}
            <span className="font-semibold" style={{ color: tagMergeDialog.nearbyTag.color }}>
              {tagMergeDialog.nearbyTag.name}
            </span>{' '}
            {t('map.locationTags.mergeQuestion')}{' '}
            <span className="font-semibold" style={{ color: tagMergeDialog.nearbyTag.color }}>
              {tagMergeDialog.nearbyTag.name}
            </span>{' '}
            {t('map.locationTags.mergeAssigned')}{' '}
            <span className="font-semibold" style={{ color: tagMergeDialog.draggedTag.color }}>
              {tagMergeDialog.draggedTag.name}
            </span>{' '}
            {t('map.locationTags.mergeDeleted')}
          </p>
          <div className="flex gap-2">
            <button
              onClick={() => {
                mergeTagMutation.mutate({
                  targetId: tagMergeDialog.nearbyTag.id,
                  sourceId: tagMergeDialog.draggedTag.id,
                })
              }}
              disabled={mergeTagMutation.isPending}
              className="flex-1 py-1.5 text-xs font-medium rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
            >
              {mergeTagMutation.isPending ? t('map.locationTags.merging') : t('map.locationTags.merge')}
            </button>
            <button
              onClick={cancelMerge}
              className="flex-1 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              {t('account.actions.cancel')}
            </button>
          </div>
        </div>
      )}
    </>
  )
}
