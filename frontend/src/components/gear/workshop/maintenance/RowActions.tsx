import { Pencil, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

const iconButton =
  'inline-flex size-9 cursor-pointer items-center justify-center rounded-lg border border-neutral-300 text-neutral-700 hover:bg-neutral-100 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800'

/** Edits or deletes the entry of a care list. */
export function RowActions({ onEdit, onDelete }: { onEdit: () => void; onDelete: () => void }) {
  const { t } = useTranslation()
  return (
    <>
      <button
        type="button"
        className={iconButton}
        aria-label={t('gearPages.actions.edit')}
        title={t('gearPages.actions.edit')}
        onClick={onEdit}
      >
        <Pencil className="size-4" aria-hidden="true" />
      </button>
      <button
        type="button"
        className={iconButton}
        aria-label={t('gearPages.actions.delete')}
        title={t('gearPages.actions.delete')}
        onClick={onDelete}
      >
        <Trash2 className="size-4" aria-hidden="true" />
      </button>
    </>
  )
}
