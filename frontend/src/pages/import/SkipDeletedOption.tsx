import { useTranslation } from 'react-i18next'

interface SkipDeletedOptionProps {
  includeDeleted: boolean
  onChange: (includeDeleted: boolean) => void
  /** What else the import brings that follows the same choice: planned routes, or photos and videos. */
  also?: 'routes' | 'media'
}

/** Whether an import leaves out what the account has deleted. */
export function SkipDeletedOption({ includeDeleted, onChange, also }: SkipDeletedOptionProps) {
  const { t } = useTranslation()
  return (
    <label className="flex gap-3 cursor-pointer">
      <input
        type="checkbox"
        checked={!includeDeleted}
        onChange={e => onChange(!e.target.checked)}
        className="mt-0.5 w-4 h-4 shrink-0 accent-accent-DEFAULT"
      />
      <span>
        <span className="block text-sm font-medium">{t('importsPage.skipDeleted.label')}</span>
        <span className="block text-xs text-neutral-500">
          {also === 'routes' && t('importsPage.skipDeleted.descWithRoutes')}
          {also === 'media' && t('importsPage.skipDeleted.descWithMedia')}
          {!also && t('importsPage.skipDeleted.desc')}
        </span>
      </span>
    </label>
  )
}
