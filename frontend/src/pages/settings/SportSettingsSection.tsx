import { useState, useMemo } from 'react'
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import { CATEGORIES, SPORT_DEFS } from '@/lib/sportTaxonomy'
import ColorPicker from '@/components/ColorPicker'
import { useQuery } from '@tanstack/react-query'
import { fetchSportTypeStats } from '@/api/stats'
import { localizeString } from '@/i18n/localizedString'

export function SportSettingsSection() {
  const { t } = useTranslation()
  const { getSportColor, setSportColor, resetSportColor, customColors, resetAllColors, hideUnused, setHideUnused } =
    useGlobalSportSettings()

  // Expanded state for the color list
  const [colorsOpen, setColorsOpen] = useState(false)

  // Preview colors (not persisted yet) — key: sportType
  const [pendingColors, setPendingColors] = useState<Record<string, string>>({})

  const { data: statsData, isLoading: statsLoading } = useQuery({
    queryKey: ['sport-type-stats'],
    queryFn: () => fetchSportTypeStats(),
  })

  const existingSportTypes = useMemo<Set<string>>(() => {
    if (!statsData) return new Set()
    return new Set(statsData.map(s => s.sport_type))
  }, [statsData])

  const categoryGroups = useMemo(() => {
    return CATEGORIES.map(cat => {
      let sports = SPORT_DEFS.filter(s => s.categoryKey === cat.key)
      if (hideUnused && statsData) {
        sports = sports.filter(s => existingSportTypes.has(s.sportType))
      }
      return { cat, sports }
    }).filter(g => g.sports.length > 0)
  }, [hideUnused, statsData, existingSportTypes])

  const hasCustomColors = Object.keys(customColors).length > 0

  // Set preview color for a sport
  function previewSport(sportType: string, hex: string) {
    setPendingColors(prev => ({ ...prev, [sportType]: hex }))
  }

  // Confirm preview and persist it
  function confirmSport(sportType: string, hex: string) {
    setSportColor(sportType, hex)
    setPendingColors(prev => {
      const n = { ...prev }
      delete n[sportType]
      return n
    })
  }

  // Discard preview and reset picker to the original value
  function cancelSport(sportType: string) {
    setPendingColors(prev => {
      const n = { ...prev }
      delete n[sportType]
      return n
    })
  }

  // Preview category color: all sports in the category at once
  function previewCategory(catKey: string, hex: string) {
    const sports = SPORT_DEFS.filter(s => s.categoryKey === catKey)
    setPendingColors(prev => {
      const n = { ...prev }
      for (const s of sports) n[s.sportType] = hex
      return n
    })
  }

  function confirmCategory(catKey: string, hex: string) {
    const sports = SPORT_DEFS.filter(s => s.categoryKey === catKey)
    for (const s of sports) setSportColor(s.sportType, hex)
    setPendingColors(prev => {
      const n = { ...prev }
      for (const s of sports) delete n[s.sportType]
      return n
    })
  }

  function cancelCategory(catKey: string) {
    const sports = SPORT_DEFS.filter(s => s.categoryKey === catKey)
    setPendingColors(prev => {
      const n = { ...prev }
      for (const s of sports) delete n[s.sportType]
      return n
    })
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

          {/* Loading hint only during the initial load */}
          {hideUnused && statsLoading && (
            <p className="text-xs text-neutral-400">{t('settingsPage.sports.loadingStats')}</p>
          )}

          {/* Color list */}
          <div className="space-y-5">
            {categoryGroups.map(({ cat, sports }) => {
              // Representative category color for the category picker:
              // first sport in the category (possibly with a pending preview)
              const catPreviewColor =
                sports.length > 0
                  ? (pendingColors[sports[0].sportType] ?? getSportColor(sports[0].sportType))
                  : cat.color

              return (
                <div key={cat.key}>
                  {/* Category header with category color picker */}
                  <div className="flex items-center gap-2 mb-2">
                    <ColorPicker
                      value={catPreviewColor}
                      onChange={hex => previewCategory(cat.key, hex)}
                      onConfirm={hex => confirmCategory(cat.key, hex)}
                      onCancel={() => cancelCategory(cat.key)}
                    />
                    <span className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
                      {localizeString(cat.labels)}
                    </span>
                    <span className="text-xs text-neutral-400 dark:text-neutral-600 font-normal normal-case tracking-normal">
                      {t('settingsPage.sports.applyColorToCategory')}
                    </span>
                  </div>

                  {/* Einzelne Sportarten */}
                  <div className="space-y-1.5 pl-2 border-l-2 border-neutral-100 dark:border-neutral-800">
                    {sports.map(s => {
                      const displayColor = pendingColors[s.sportType] ?? getSportColor(s.sportType)
                      const isCustom = !!customColors[s.sportType]
                      const hasPending = s.sportType in pendingColors

                      return (
                        <div key={s.sportType} className="flex items-center gap-3">
                          <ColorPicker
                            value={displayColor}
                            onChange={hex => previewSport(s.sportType, hex)}
                            onConfirm={hex => confirmSport(s.sportType, hex)}
                            onCancel={() => cancelSport(s.sportType)}
                          />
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
                              onClick={() => resetSportColor(s.sportType)}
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
              )
            })}
          </div>

          {hasCustomColors && (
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
