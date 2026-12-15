import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import ColorPicker from '@/components/ColorPicker'
import type { useLocationTags } from './useLocationTags'

type DialogProps = ReturnType<typeof useLocationTags>['dialogs']

function DropLocationDialog({
  activityCount,
  confirmDrop,
  cancelDrop,
}: Pick<DialogProps, 'confirmDrop' | 'cancelDrop'> & { activityCount: number }) {
  const { t } = useTranslation()

  const [dropNameInput, setDropNameInput] = useState('')
  const [dropColorInput, setDropColorInput] = useState('#f97316')
  const handleDropConfirm = () => confirmDrop(dropNameInput, dropColorInput)
  return (
    <div className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 z-50 w-72 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl p-4 space-y-3">
      <div className="flex items-center justify-between">
        <span className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">
          {t('map.locationTags.newLocation')}
        </span>
        <button
          onClick={cancelDrop}
          className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer"
        >
          <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
            <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
          </svg>
        </button>
      </div>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {t('map.locationTags.assignmentCount', { count: activityCount })}
      </p>
      <input
        type="text"
        value={dropNameInput}
        onChange={e => setDropNameInput(e.target.value)}
        onKeyDown={e => {
          if (e.key === 'Enter') handleDropConfirm()
        }}
        placeholder={t('map.locationTags.locationNamePlaceholder')}
        autoFocus
        className="w-full px-2.5 py-1.5 text-xs rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
      />
      <div className="space-y-1.5">
        <div className="flex items-center gap-1.5 flex-wrap">
          {['#f97316', '#3b82f6', '#10b981', '#8b5cf6', '#f43f5e', '#06b6d4', '#eab308', '#6b7280'].map(c => (
            <button
              key={c}
              type="button"
              onClick={() => setDropColorInput(c)}
              className="w-5 h-5 rounded-full border-2 cursor-pointer"
              style={{
                backgroundColor: c,
                borderColor: dropColorInput === c ? '#f97316' : 'transparent',
                transform: dropColorInput === c ? 'scale(1.15)' : 'scale(1)',
              }}
            />
          ))}
        </div>
        <ColorPicker value={dropColorInput} onChange={setDropColorInput} />
      </div>
      <button
        onClick={handleDropConfirm}
        disabled={!dropNameInput.trim()}
        className="w-full py-1.5 text-xs font-medium rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
      >
        {t('map.locationTags.createAndAssign')}
      </button>
    </div>
  )
}

export function LocationDialogs({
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
      {newLocationPick?.dropLngLat && (
        <DropLocationDialog
          activityCount={newLocationPick.activityIDs.length}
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
