import { useState, useMemo } from 'react'
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useSportColorEditor } from '@/components/useSportColorEditor'
import { CATEGORIES, sportsInCategory, type SportDef } from '@/lib/sportTaxonomy'
import { categoryColorKey, type SportColorPatch } from '@/lib/sportColors'
import { getOptionKey } from '@/lib/sportOptions'
import { localizeString } from '@/i18n/localizedString'

export function SportSettingsSection() {
  const { t } = useTranslation()
  const [colorsOpen, setColorsOpen] = useState(false)
  const [preview, setPreview] = useState<SportColorPatch['colors'] | null>(null)
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const {
    colorPicker,
    groupColorPicker,
    saveColors,
    customColors,
    resetAllColors,
    hideUnused,
    setHideUnused,
    stats,
    statsHint,
  } = useSportColorEditor(preview, setPreview)

  const categoryGroups = useMemo(() => {
    const existing = stats && new Set(stats.map(s => s.sport_type))
    const usedKeys =
      stats && new Set(stats.map(s => getOptionKey({ value: s.sport_type, subType: s.sub_type ?? undefined })))
    // A subtype with a color of its own stays listed under its sport, so that it can be reset.
    const subTypesOf = (sport: SportDef) =>
      sport.subTypes
        .map(sub => ({ key: getOptionKey({ value: sport.sportType, subType: sub.subType }), sub }))
        .filter(({ key, sub }) => !!customColors[key] || (usedKeys ? usedKeys.has(key) : sub.selectable))
    return CATEGORIES.map(cat => {
      const all = sportsInCategory(cat.key)
      const sports = (existing ? all.filter(s => existing.has(s.sportType)) : all).map(sport => ({
        sport,
        subTypes: subTypesOf(sport),
      }))
      const keys = sports.flatMap(({ sport, subTypes }) => [sport.sportType, ...subTypes.map(st => st.key)])
      return { cat, sports, keys }
    }).filter(g => g.sports.length > 0)
  }, [stats, customColors])

  const hasCustomColors = Object.keys(customColors).length > 0

  function toggle(sportType: string) {
    setExpanded(previous => {
      const next = new Set(previous)
      if (!next.delete(sportType)) next.add(sportType)
      return next
    })
  }

  function colorRow(key: string, label: string) {
    // A category preview drops the color of its sports, so the value may be null.
    const hasPending = !!preview && key in preview
    return (
      <>
        {colorPicker(key)}
        <span
          className={`flex-1 text-sm ${hasPending ? 'text-[color:var(--color-accent-DEFAULT,#F97316)]' : 'text-neutral-800 dark:text-neutral-200'}`}
        >
          {label}
          {hasPending && <span className="text-xs ml-1 opacity-70">{t('settingsPage.sports.previewSuffix')}</span>}
        </span>
        {customColors[key] && !hasPending && (
          <button
            onClick={() => saveColors({ [key]: null })}
            className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors cursor-pointer"
          >
            {t('settingsPage.sports.reset')}
          </button>
        )}
      </>
    )
  }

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
            {categoryGroups.map(({ cat, sports, keys }) => (
              <div key={cat.key}>
                {/* Category header with category color picker */}
                <div className="flex flex-wrap items-center gap-2 mb-2">
                  {groupColorPicker(keys, cat.key)}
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
                      onClick={() => saveColors({ [categoryColorKey(cat.key)]: null })}
                      className="ml-auto text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer"
                    >
                      {t('settingsPage.sports.reset')}
                    </button>
                  )}
                </div>

                <div className="space-y-1.5 pl-2 border-l-2 border-neutral-100 dark:border-neutral-800">
                  {sports.map(({ sport, subTypes }) => {
                    const isExpanded = expanded.has(sport.sportType)
                    return (
                      <div key={sport.sportType}>
                        <div className="flex items-center gap-3">
                          {colorRow(sport.sportType, localizeString(sport.labels))}
                          {subTypes.length > 0 && (
                            <button
                              onClick={() => toggle(sport.sportType)}
                              aria-label={t(
                                isExpanded ? 'map.filters.collapseColorGroup' : 'map.filters.expandColorGroup',
                                { name: localizeString(sport.labels) },
                              )}
                              aria-expanded={isExpanded}
                              className="p-0.5 text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer"
                            >
                              <ChevronDown
                                className={`w-4 h-4 transition-transform ${isExpanded ? 'rotate-180' : ''}`}
                              />
                            </button>
                          )}
                        </div>
                        {isExpanded && (
                          <div className="ml-6 mt-1.5 space-y-1.5">
                            {subTypes.map(({ key, sub }) => (
                              <div key={key} className="flex items-center gap-3">
                                {colorRow(key, localizeString(sub.labels))}
                              </div>
                            ))}
                          </div>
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
