import { useState, useMemo } from 'react'
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useSportColorEditor } from '@/components/useSportColorEditor'
import { CATEGORIES, sportsInCategory } from '@/lib/sportTaxonomy'
import { categoryColorKey, type SportColors } from '@/lib/sportColors'
import { localizeString } from '@/i18n/localizedString'

export function SportSettingsSection() {
  const { t } = useTranslation()
  const [colorsOpen, setColorsOpen] = useState(false)
  const [preview, setPreview] = useState<SportColors | null>(null)
  const { colorPicker, setSportColors, customColors, resetAllColors, hideUnused, setHideUnused, stats, statsHint } =
    useSportColorEditor(preview, setPreview)

  const categoryGroups = useMemo(() => {
    const existing = stats && new Set(stats.map(s => s.sport_type))
    return CATEGORIES.map(cat => {
      const sports = sportsInCategory(cat.key)
      return { cat, sports: existing ? sports.filter(s => existing.has(s.sportType)) : sports }
    }).filter(g => g.sports.length > 0)
  }, [stats])

  const hasCustomColors = Object.keys(customColors).length > 0

  return (
    <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
      {/* Header — always visible, toggles the color list */}
      <button
        type="button"
        onClick={() => setColorsOpen(o => !o)}
        className="w-full flex items-center justify-between px-6 py-4 text-left hover:bg-neutral-50 dark:hover:bg-neutral-800/50 cursor-pointer transition-colors"
      >
        <div>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
            {t('settingsPage.sports.title')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-0.5">
            {t('settingsPage.sports.description')}
          </p>
        </div>
        {/* Chevron */}
        <ChevronDown
          className={`w-5 h-5 text-neutral-400 flex-shrink-0 transition-transform duration-200 ${colorsOpen ? 'rotate-180' : ''}`}
        />
      </button>

      {/* Expanded content */}
      {colorsOpen && (
        <div className="px-6 pb-6 space-y-5 border-t border-neutral-100 dark:border-neutral-800 pt-4">
          {/* Hide unused toggle */}
          <label className="flex items-start gap-3 cursor-pointer group">
            <input
              type="checkbox"
              checked={hideUnused}
              onChange={e => setHideUnused(e.target.checked)}
              className="mt-0.5 h-4 w-4 rounded border-neutral-300 dark:border-neutral-600 accent-accent-DEFAULT cursor-pointer flex-shrink-0"
            />
            <div>
              <span className="text-sm font-medium text-neutral-800 dark:text-neutral-200 group-hover:text-neutral-900 dark:group-hover:text-neutral-100">
                {t('settingsPage.sports.hideUnused')}
              </span>
              <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
                {t('settingsPage.sports.hideUnusedDescription')}
              </p>
            </div>
          </label>

          {statsHint && <p className="text-xs text-neutral-500 dark:text-neutral-400">{t(statsHint)}</p>}

          {/* Color list */}
          <div className="space-y-5">
            {categoryGroups.map(({ cat, sports }) => (
              <div key={cat.key}>
                {/* Category header with category color picker */}
                <div className="flex flex-wrap items-center gap-2 mb-2">
                  {colorPicker(
                    sports.map(s => s.sportType),
                    cat.key,
                  )}
                  <span className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
                    {localizeString(cat.labels)}
                  </span>
                  <span className="text-xs text-neutral-400 dark:text-neutral-600 font-normal normal-case tracking-normal">
                    {t(
                      customColors[categoryColorKey(cat.key)]
                        ? 'settingsPage.sports.categorySaved'
                        : 'settingsPage.sports.applyColorToCategory',
                    )}
                  </span>
                  {customColors[categoryColorKey(cat.key)] && (
                    <button
                      onClick={() => setSportColors([categoryColorKey(cat.key)], null)}
                      className="ml-auto text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer"
                    >
                      {t('settingsPage.sports.reset')}
                    </button>
                  )}
                </div>

                <div className="space-y-1.5 pl-2 border-l-2 border-neutral-100 dark:border-neutral-800">
                  {sports.map(s => {
                    const isCustom = !!customColors[s.sportType]
                    const hasPending = !!preview?.[s.sportType]

                    return (
                      <div key={s.sportType} className="flex items-center gap-3">
                        {colorPicker([s.sportType])}
                        <span
                          className={`flex-1 text-sm ${hasPending ? 'text-[color:var(--color-accent-DEFAULT,#F97316)]' : 'text-neutral-800 dark:text-neutral-200'}`}
                        >
                          {localizeString(s.labels)}
                          {hasPending && (
                            <span className="text-xs ml-1 opacity-70">{t('settingsPage.sports.previewSuffix')}</span>
                          )}
                        </span>
                        {isCustom && !hasPending && (
                          <button
                            onClick={() => setSportColors([s.sportType], null)}
                            className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors cursor-pointer"
                          >
                            {t('settingsPage.sports.reset')}
                          </button>
                        )}
                      </div>
                    )
                  })}
                </div>
              </div>
            ))}
          </div>

          {!statsHint && hasCustomColors && (
            <button
              onClick={resetAllColors}
              className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 underline transition-colors cursor-pointer"
            >
              {t('settingsPage.sports.resetAll')}
            </button>
          )}
        </div>
      )}
    </section>
  )
}
