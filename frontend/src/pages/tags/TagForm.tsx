import { useTranslation } from 'react-i18next'
import type { Tag } from '@/api/tags'
import { getTagBadgeStyle, tagColorPalette } from '@/lib/tagUtils'
import { displayTagName } from '@/lib/i18nDisplay'
import ColorPicker from '@/components/ColorPicker'
import { TagLocationFields } from './TagLocationFields'
import { useTagForm } from './useTagForm'

export function TagForm({ tag, onSave, onCancel }: { tag?: Tag; onSave: () => void; onCancel: () => void }) {
  const { t } = useTranslation()
  const {
    isSystemTag,
    isCreating,
    name,
    setName,
    color,
    setColor,
    description,
    setDescription,
    location,
    isPending,
    errorMsg,
    handleSubmit,
  } = useTagForm(tag, onSave)
  const displayedSystemName = tag && isSystemTag ? displayTagName(tag, t) : null

  return (
    <form onSubmit={handleSubmit} className="space-y-5">
      {/* Name */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('tagsPage.form.name')}
        </label>
        <input
          value={displayedSystemName ?? name}
          onChange={e => setName(e.target.value)}
          disabled={isSystemTag}
          title={isSystemTag ? t('tagsPage.form.systemNameLockedHint') : undefined}
          placeholder={t('tagsPage.form.namePlaceholder')}
          className="w-full px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400 disabled:opacity-60 disabled:cursor-not-allowed disabled:bg-neutral-100 dark:disabled:bg-neutral-800/50"
          required={!isSystemTag}
        />
        {isSystemTag && (
          <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
            {t('tagsPage.form.systemNameLockedHint')}
          </p>
        )}
      </div>

      {/* Description */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('tagsPage.form.description')}
        </label>
        <input
          value={description}
          onChange={e => setDescription(e.target.value)}
          placeholder={t('tagsPage.form.descriptionPlaceholder')}
          className="w-full px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
        />
      </div>

      {/* Color */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1.5">
          {t('tagsPage.form.color')}
        </label>
        <div className="flex items-center gap-2 flex-wrap">
          {tagColorPalette.map(c => (
            <button
              key={c.color}
              type="button"
              onClick={() => setColor(c.color)}
              className={`w-6 h-6 rounded-full border-2 transition-all cursor-pointer ${
                color === c.color ? 'border-accent-DEFAULT scale-120' : 'border-transparent scale-100'
              }`}
              style={{ backgroundColor: c.color }}
              title={t(`tagsPage.colors.${c.labelKey}`)}
            />
          ))}
          <ColorPicker value={color} onChange={setColor} />
          <span className="ml-1 px-2.5 py-1 rounded-full text-xs font-medium" style={getTagBadgeStyle(color)}>
            {displayedSystemName || name || t('tagsPage.form.preview')}
          </span>
        </div>
      </div>

      {/* Location and category are protected for system tags. */}
      {!isSystemTag && <TagLocationFields location={location} />}

      {/* Actions */}
      <div className="flex items-center gap-2 pt-1">
        <button
          type="submit"
          disabled={isPending || (!isSystemTag && !name.trim())}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {isCreating ? t('tagsPage.form.create') : t('tagsPage.form.save')}
        </button>
        <button
          type="button"
          onClick={onCancel}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
        >
          {t('common.cancel')}
        </button>
      </div>

      {errorMsg && (
        <p className="text-sm text-red-600 dark:text-red-400">{t('tagsPage.form.error', { message: errorMsg })}</p>
      )}
    </form>
  )
}
