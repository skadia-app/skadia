import { useState, useMemo, useEffect, useRef, useCallback } from 'react'
import { ChevronDown } from 'lucide-react'
import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useUser } from '@/providers/UserProvider'
import { useAccentColor, ACCENT_PALETTE, DEFAULT_ACCENT_COLOR, deriveAccentEntry } from '@/lib/accentColor'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import { CATEGORIES, SPORT_DEFS } from '@/lib/sportTaxonomy'
import ColorPicker from '@/components/ColorPicker'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { Link } from 'react-router-dom'
import {
  getHotfolderSettings,
  updateHotfolderSettings,
  getHeatmapSettings,
  updateHeatmapSettings,
} from '@/api/settings'
import { getImportSettings, updateImportSettings, type ImportSettings, type ConflictStrategy } from '@/api/importWizard'
import { fetchSportTypeStats } from '@/api/stats'
import { backfillPhash } from '@/api/activityPhotos'
import { useToast } from '@/lib/toast'
import FileSchemaSettings from '@/components/FileSchemaSettings'
import LLMSettingsPage from './LLMSettingsPage'
import ChatProfileSettings from '@/components/ChatProfileSettings'
import UserLLMModelSettings from '@/components/UserLLMModelSettings'
import ChatWriteToolSettings from '@/components/ChatWriteToolSettings'
import ChatWriteTrustSettings from '@/components/ChatWriteTrustSettings'
import { WeatherSettings } from '@/components/WeatherSettings'
import AccountSettingsTab from '@/pages/settings/AccountSettingsTab'
import AdminSettingsTab from '@/pages/settings/AdminSettingsTab'
import { ADMIN_SUB_TABS, type AdminSubTab, resolveAdminSubTab } from '@/pages/settings/adminSubTabs'
import { MLServiceSection } from '@/pages/settings/MLServiceSection'
import { NotificationSettingsSection } from '@/pages/settings/NotificationSettingsSection'
import { ValuePlausibilitySettingsSection } from '@/pages/settings/ValuePlausibilitySettingsSection'
import { UserCustomLayersSection } from '@/components/UserCustomLayersSection'
import AvailableRegions, { GeodataAdminHint } from '@/components/geodata/AvailableRegions'
import { useMapLayers } from '@/hooks/useMapLayers'
import { loadDefaultBaseStyle, saveDefaultBaseStyle } from '@/lib/mapDefaults'
import Toggle from '@/components/Toggle'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { featureConfigured } from '@/lib/deploymentCapabilities'
import { useCapabilities } from '@/hooks/useCapabilities'
import { localizeString } from '@/i18n/localizedString'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { AutomatischeAnalysenSection } from '@/pages/settings/AnalysisSettingsSection'
import { PhotoPreviewSection } from '@/pages/settings/PhotoPreviewSection'
import { GeocodingFallbackSection, GeosearchOnlineSection } from '@/pages/settings/GeocodingSettingsSections'

export { GeosearchOnlineSection }

export { PhotoPreviewSection }

export { AutomatischeAnalysenSection }

function settingsConflictStrategyOptions(t: TFunction): Array<{ value: ConflictStrategy; label: string }> {
  return [
    { value: 'enrich_missing', label: t('settingsPage.import.conflict.enrichMissingRecommended') },
    { value: 'replace_all', label: t('settingsPage.import.conflict.replaceAlways') },
    { value: 'skip', label: t('settingsPage.import.conflict.skipAlways') },
  ]
}

type SettingsTab = 'general' | 'import' | 'karte' | 'analysen' | 'ai' | 'konto' | 'admin'
const VALID_TABS = new Set<SettingsTab>(['general', 'import', 'karte', 'analysen', 'ai', 'konto', 'admin'])

export default function SettingsPage() {
  const { addToast } = useToast()
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { accent, setAccent } = useAccentColor()
  const { isAdmin } = useUser()
  const { data: capabilities } = useCapabilities()
  const [searchParams, setSearchParams] = useSearchParams()
  const rawTab = searchParams.get('tab')
  const activeTab: SettingsTab =
    VALID_TABS.has(rawTab as SettingsTab) && (rawTab !== 'admin' || isAdmin) ? (rawTab as SettingsTab) : 'general'
  const activeAdminSection: AdminSubTab = resolveAdminSubTab(searchParams.get('section'))

  const setActiveTab = useCallback(
    (tab: SettingsTab) => {
      setSearchParams(
        prev => {
          const next = new URLSearchParams(prev)
          if (tab === 'general') next.delete('tab')
          else next.set('tab', tab)
          if (tab !== 'admin') next.delete('section')
          return next
        },
        { replace: true },
      )
    },
    [setSearchParams],
  )

  const setAdminSection = useCallback(
    (section: AdminSubTab) => {
      setSearchParams(
        prev => {
          const next = new URLSearchParams(prev)
          next.set('tab', 'admin')
          if (section === 'users') next.delete('section')
          else next.set('section', section)
          return next
        },
        { replace: true },
      )
    },
    [setSearchParams],
  )

  const { data: settings, isLoading } = useQuery({
    queryKey: ['hotfolder-settings'],
    queryFn: getHotfolderSettings,
    enabled: activeTab === 'import',
  })

  const toggleMutation = useMutation({
    mutationFn: updateHotfolderSettings,
    onSuccess: data => queryClient.setQueryData(['hotfolder-settings'], data),
    onError: () => {
      addToast({ type: 'error', title: t('settingsPage.import.hotfolderSaveFailed'), duration: 0 })
      queryClient.invalidateQueries({ queryKey: ['hotfolder-settings'] })
    },
  })

  const tabListRef = useRef<HTMLDivElement>(null)

  const handleTabKeyDown = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    if (!tabListRef.current) return
    const tabs = Array.from(tabListRef.current.querySelectorAll<HTMLButtonElement>('[role="tab"]'))
    const currentIndex = tabs.findIndex(t => t === document.activeElement)
    let nextIndex: number

    if (e.key === 'ArrowDown' || e.key === 'ArrowRight') {
      e.preventDefault()
      nextIndex = currentIndex < tabs.length - 1 ? currentIndex + 1 : 0
    } else if (e.key === 'ArrowUp' || e.key === 'ArrowLeft') {
      e.preventDefault()
      nextIndex = currentIndex > 0 ? currentIndex - 1 : tabs.length - 1
    } else if (e.key === 'Home') {
      e.preventDefault()
      nextIndex = 0
    } else if (e.key === 'End') {
      e.preventDefault()
      nextIndex = tabs.length - 1
    } else {
      return
    }

    tabs[nextIndex].focus()
    tabs[nextIndex].click()
  }, [])

  const personalTabs = [
    { id: 'general' as const, label: t('settingsPage.tabs.general') },
    { id: 'konto' as const, label: t('settingsPage.tabs.account') },
    { id: 'import' as const, label: t('settingsPage.tabs.import') },
    { id: 'karte' as const, label: t('settingsPage.tabs.map') },
    { id: 'analysen' as const, label: t('settingsPage.tabs.analysis') },
    { id: 'ai' as const, label: t('settingsPage.tabs.ai') },
  ]

  const mobileSelectValue = activeTab === 'admin' && isAdmin ? `admin:${activeAdminSection}` : activeTab

  const handleMobileSelectChange = (value: string) => {
    if (value.startsWith('admin:')) {
      setAdminSection(value.slice('admin:'.length) as AdminSubTab)
    } else {
      setActiveTab(value as SettingsTab)
    }
  }

  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('settingsPage.title')}</h1>

      {/* Mobile navigation selector */}
      <div className="md:hidden">
        <select
          aria-label={t('settingsPage.tabs.ariaLabel')}
          value={mobileSelectValue}
          onChange={e => handleMobileSelectChange(e.target.value)}
          className="w-full rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
        >
          <optgroup label={t('settingsPage.title')}>
            {personalTabs.map(tab => (
              <option key={tab.id} value={tab.id}>
                {tab.label}
              </option>
            ))}
          </optgroup>
          {isAdmin && (
            <optgroup label={t('settingsPage.tabs.admin')}>
              {ADMIN_SUB_TABS.map(section => (
                <option key={section.id} value={`admin:${section.id}`}>
                  {t(section.labelKey)}
                </option>
              ))}
            </optgroup>
          )}
        </select>
      </div>

      <div className="flex flex-col md:flex-row gap-8 items-start">
        {/* Desktop vertical sidebar */}
        <aside className="hidden md:block w-56 shrink-0 sticky top-20 max-h-[calc(100vh-6rem)] overflow-y-auto pr-1">
          <div ref={tabListRef} onKeyDown={handleTabKeyDown} className="space-y-6">
            <div className="space-y-1">
              <p
                id="settings-sidebar-personal-heading"
                className="px-3 pb-1 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500"
              >
                {t('settingsPage.title')}
              </p>
              <div
                role="tablist"
                aria-orientation="vertical"
                aria-labelledby="settings-sidebar-personal-heading"
                className="space-y-1"
              >
                {personalTabs.map((tab, idx) => {
                  const selected = activeTab === tab.id
                  const tabbable = activeTab === 'admin' ? idx === 0 : selected
                  return (
                    <button
                      key={tab.id}
                      type="button"
                      role="tab"
                      aria-selected={selected}
                      aria-controls={`settings-panel-${tab.id}`}
                      id={`settings-tab-${tab.id}`}
                      tabIndex={tabbable ? 0 : -1}
                      onClick={() => setActiveTab(tab.id)}
                      className={`w-full text-left px-3 py-2 rounded-lg text-sm font-medium cursor-pointer transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT ${
                        selected
                          ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 text-accent-DEFAULT'
                          : 'text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800/70'
                      }`}
                    >
                      {tab.label}
                    </button>
                  )
                })}
              </div>
            </div>

            {isAdmin && (
              <div className="space-y-1 pt-4 border-t border-neutral-200 dark:border-neutral-800">
                <p
                  id="settings-sidebar-admin-heading"
                  className="px-3 pb-1 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500"
                >
                  {t('settingsPage.tabs.admin')}
                </p>
                <div
                  role="tablist"
                  aria-orientation="vertical"
                  aria-labelledby="settings-sidebar-admin-heading"
                  className="space-y-1"
                >
                  {ADMIN_SUB_TABS.map((section, idx) => {
                    const selected = activeTab === 'admin' && activeAdminSection === section.id
                    const tabbable = activeTab === 'admin' ? selected : idx === 0
                    return (
                      <button
                        key={section.id}
                        type="button"
                        role="tab"
                        aria-selected={selected}
                        aria-controls="settings-panel-admin"
                        id={`settings-tab-admin-${section.id}`}
                        tabIndex={tabbable ? 0 : -1}
                        onClick={() => setAdminSection(section.id)}
                        className={`w-full text-left px-3 py-2 rounded-lg text-sm font-medium cursor-pointer transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT ${
                          selected
                            ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 text-accent-DEFAULT'
                            : 'text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800/70'
                        }`}
                      >
                        {t(section.labelKey)}
                      </button>
                    )
                  })}
                </div>
              </div>
            )}
          </div>
        </aside>

        <div className="min-w-0 flex-1 w-full">
          {activeTab === 'konto' && (
            <div role="tabpanel" id="settings-panel-konto" aria-labelledby="settings-tab-konto">
              <AccountSettingsTab />
            </div>
          )}

          {activeTab === 'admin' && isAdmin && (
            <div role="tabpanel" id="settings-panel-admin" aria-labelledby={`settings-tab-admin-${activeAdminSection}`}>
              <AdminSettingsTab hideSubTabBar />
            </div>
          )}

          {activeTab === 'analysen' && (
            <div
              role="tabpanel"
              id="settings-panel-analysen"
              aria-labelledby="settings-tab-analysen"
              className="space-y-8"
            >
              <AutomatischeAnalysenSection />
            </div>
          )}

          {activeTab === 'ai' && (
            <div role="tabpanel" id="settings-panel-ai" aria-labelledby="settings-tab-ai" className="space-y-8">
              {isAdmin && <LLMSettingsPage />}
              {isAdmin && featureConfigured(capabilities, 'ml_service') && <MLServiceSection />}
              <NotificationSettingsSection />
              <UserLLMModelSettings />
              <ChatProfileSettings />
              <ChatWriteToolSettings />
              <ChatWriteTrustSettings />
            </div>
          )}

          {activeTab === 'general' && (
            <div
              role="tabpanel"
              id="settings-panel-general"
              aria-labelledby="settings-tab-general"
              className="space-y-8"
            >
              <div className="rounded-lg bg-neutral-50 dark:bg-neutral-800/50 border border-neutral-200 dark:border-neutral-700 px-4 py-3 text-sm text-neutral-600 dark:text-neutral-400">
                {t('settingsPage.general.workshopHintPrefix')}{' '}
                <Link to="/workshop" className="text-accent-DEFAULT hover:text-accent-600 font-medium">
                  {t('settingsPage.general.workshopLink')}
                </Link>
                .
              </div>

              {/* Erscheinungsbild */}
              <SettingsSection
                title={t('settingsPage.general.appearanceTitle')}
                description={t('settingsPage.general.appearanceDescription')}
              >
                <div className="flex flex-wrap items-center gap-3">
                  <ColorPicker value={accent.shade500} onChange={hex => setAccent(deriveAccentEntry(hex))} />
                  {accent.shade500.toLowerCase() !== DEFAULT_ACCENT_COLOR.toLowerCase() && (
                    <button
                      onClick={() => setAccent(ACCENT_PALETTE[0])}
                      className="rounded-lg border border-neutral-200 dark:border-neutral-700 px-3 py-1.5 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
                    >
                      {t('settingsPage.general.resetAccent')}
                    </button>
                  )}
                </div>
              </SettingsSection>

              <PhotoPreviewSection />

              {/* Wetterdaten */}
              <WeatherSettings />

              {/* Sportarten */}
              <SportSettingsSection />

              {/* Automation */}
              <SettingsSection
                title={t('settingsPage.general.automationTitle')}
                description={t('settingsPage.general.automationDescription')}
              >
                <Link
                  to="/settings/rules"
                  className="inline-block px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors"
                >
                  {t('settingsPage.general.automationRules')}
                </Link>
              </SettingsSection>

              {/* Privacy */}
              <SettingsSection
                title={t('settingsPage.general.privacyTitle')}
                description={t('settingsPage.general.privacyDescription')}
              >
                <Link
                  to="/settings/privacy"
                  className="inline-block px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors"
                >
                  {t('settingsPage.general.managePrivateZones')}
                </Link>
              </SettingsSection>
            </div>
          )}

          {activeTab === 'import' && (
            <div role="tabpanel" id="settings-panel-import" aria-labelledby="settings-tab-import" className="space-y-8">
              {/* Hotfolder */}
              <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
                <div className="flex items-start justify-between">
                  <div>
                    <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
                      {t('settingsPage.import.hotfolderTitle')}
                    </h2>
                    <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
                      {t('settingsPage.import.hotfolderDescription')}
                    </p>
                    {settings && !settings.can_edit && (
                      <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">
                        {t('settingsPage.import.hotfolderManaged')}
                      </p>
                    )}
                  </div>

                  <Toggle
                    checked={!!settings?.hotfolder_enabled}
                    onChange={enabled => toggleMutation.mutate(enabled)}
                    disabled={!settings?.can_edit || toggleMutation.isPending}
                    aria-label={t('settingsPage.import.hotfolderToggle')}
                  />
                </div>

                {isLoading ? (
                  <p className="text-sm text-neutral-400">{t('settingsPage.loading')}</p>
                ) : !settings ? (
                  <p className="text-sm text-red-600 dark:text-red-400">
                    {t('settingsPage.import.hotfolderLoadFailed')}
                  </p>
                ) : (
                  <>
                    <div className="flex items-center gap-2 text-sm">
                      <span className="text-neutral-500 dark:text-neutral-400">
                        {t('settingsPage.import.pathLabel')}
                      </span>
                      <span className="font-mono text-neutral-800 dark:text-neutral-200 bg-neutral-50 dark:bg-neutral-800 px-2 py-1 rounded">
                        {settings?.hotfolder_path || t('settingsPage.import.notConfigured')}
                      </span>
                    </div>

                    <div className="flex items-center gap-2 text-sm">
                      <span className="text-neutral-500 dark:text-neutral-400">
                        {t('settingsPage.import.statusLabel')}
                      </span>
                      {settings?.hotfolder_active ? (
                        <span className="inline-flex items-center gap-1.5">
                          <span className="w-2 h-2 rounded-full bg-emerald-500" />
                          <span className="text-emerald-600 dark:text-emerald-400">
                            {t('settingsPage.import.active')}
                          </span>
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1.5">
                          <span className="w-2 h-2 rounded-full bg-neutral-400" />
                          <span className="text-neutral-500 dark:text-neutral-400">
                            {t('settingsPage.import.inactive')}
                          </span>
                        </span>
                      )}
                    </div>
                  </>
                )}
              </section>

              {/* File storage */}
              <FileSchemaSettings />

              {/* Import settings */}
              <ImportSettingsSection />

              {/* Value check */}
              <ValuePlausibilitySettingsSection />
            </div>
          )}

          {activeTab === 'karte' && (
            <div role="tabpanel" id="settings-panel-karte" aria-labelledby="settings-tab-karte" className="space-y-8">
              {/* Map settings */}
              <HeatmapSettingsSection />

              {/* Reverse-geocoding fallback (external service) */}
              <GeocodingFallbackSection />

              {/* Online place search (external service) */}
              <GeosearchOnlineSection />

              {/* Custom map layers (all users) */}
              <UserCustomLayersSection />

              {/* Areas this server provides geodata for (all users) */}
              <AvailableRegions />

              {/* Admin hint: areas are managed under Admin -> Daten */}
              <GeodataAdminHint />
            </div>
          )}
        </div>
      </div>
    </div>
  )
}

function SportSettingsSection() {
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

function HeatmapSettingsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const unitFormatters = useUnitFormatters()
  const [localRadius, setLocalRadius] = useState<number | null>(null)
  const [localInterval, setLocalInterval] = useState<number | null>(null)
  const [localThreshold, setLocalThreshold] = useState<number | null>(null)
  const [localFilterMap, setLocalFilterMap] = useState<boolean | null>(null)
  const [localFilterActivity, setLocalFilterActivity] = useState<boolean | null>(null)
  const [defaultBaseStyle, setDefaultBaseStyle] = useState<string>(loadDefaultBaseStyle)

  // Dynamic base styles from server — replaces the old parallel hardcoded list.
  const { base: baseLayers, disabled: disabledLayers, isLoading: layersLoading, capabilitiesLoading } = useMapLayers()

  // If the stored default refers to a layer that no longer exists (e.g. admin
  // deleted/disabled it), fall back to the first available layer and persist that
  // so the next reload doesn't trigger React's "value not in options" warning.
  // Skip while loading (layers or capabilities) and never overwrite when the
  // stored layer is only capability-blocked (present in disabledLayers).
  useEffect(() => {
    if (layersLoading || capabilitiesLoading) return
    if (baseLayers.length === 0) return
    if (!defaultBaseStyle) return
    if (baseLayers.some(l => l.key === defaultBaseStyle)) return
    if (disabledLayers.some(d => d.layer.key === defaultBaseStyle)) return
    const fallback = baseLayers[0].key
    setDefaultBaseStyle(fallback)
    saveDefaultBaseStyle(fallback)
  }, [baseLayers, disabledLayers, defaultBaseStyle, layersLoading, capabilitiesLoading])

  const { data: heatmapSettings } = useQuery({
    queryKey: ['heatmap-settings'],
    queryFn: getHeatmapSettings,
  })

  // Terra Incognita Radius aus Enrichment-Settings
  const { settings: enrichSettings, mutation: enrichMutation } = useEnrichmentSettings()
  const radiusMut = {
    mutate: (val: number) => {
      enrichMutation.mutate(
        { terra_incognita_radius_m: val },
        {
          onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['terra-incognita'] })
            setLocalRadius(null)
          },
        },
      )
    },
    isPending: enrichMutation.isPending,
  }
  const currentRadius = localRadius ?? enrichSettings?.terra_incognita_radius_m ?? 1000
  const radiusDirty = localRadius !== null && localRadius !== (enrichSettings?.terra_incognita_radius_m ?? 1000)
  const fmtDistance = unitFormatters.formatDistanceCompact

  const updateHeatmapMut = useMutation({
    mutationFn: updateHeatmapSettings,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['heatmap-settings'] })
      setLocalInterval(null)
      setLocalThreshold(null)
      setLocalFilterMap(null)
      setLocalFilterActivity(null)
    },
  })

  const currentInterval = localInterval ?? heatmapSettings?.sampling_interval_m ?? 20
  const currentThreshold = localThreshold ?? heatmapSettings?.teleport_threshold_m ?? 2000
  const currentFilterMap = localFilterMap ?? heatmapSettings?.teleport_filter_map ?? true
  const currentFilterActivity = localFilterActivity ?? heatmapSettings?.teleport_filter_activity ?? true

  const isDirty =
    (localInterval !== null && localInterval !== heatmapSettings?.sampling_interval_m) ||
    (localThreshold !== null && localThreshold !== heatmapSettings?.teleport_threshold_m) ||
    (localFilterMap !== null && localFilterMap !== heatmapSettings?.teleport_filter_map) ||
    (localFilterActivity !== null && localFilterActivity !== heatmapSettings?.teleport_filter_activity)

  return (
    <SettingsSection title={t('settingsPage.map.title')} description={t('settingsPage.map.description')}>
      {/* Default map style */}
      <div>
        <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300 block mb-1">
          {t('settingsPage.map.defaultStyle')}
        </label>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mb-2">
          {t('settingsPage.map.defaultStyleDescription')}
        </p>
        <select
          value={defaultBaseStyle}
          onChange={e => {
            const val = e.target.value
            setDefaultBaseStyle(val)
            saveDefaultBaseStyle(val)
          }}
          className="w-48 px-3 py-1.5 text-sm rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100"
        >
          {baseLayers.map(l => (
            <option key={l.key} value={l.key}>
              {l.name}
            </option>
          ))}
          {disabledLayers
            .filter(d => d.layer.role === 'base')
            .map(({ layer, missingCapability }) => (
              <option key={layer.key} value={layer.key} disabled>
                {t('settingsPage.map.missingCapability', { name: layer.name, capability: missingCapability })}
              </option>
            ))}
        </select>
      </div>

      {/* ── Heatmap & Terra Incognita ── */}
      <div className="border-t border-neutral-200 dark:border-neutral-700 pt-5 space-y-5">
        <h3 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.map.heatmapTerra')}
        </h3>

        <div>
          <div className="flex items-center justify-between mb-2">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('settingsPage.map.terraRadius')}
            </label>
            <span className="text-sm text-neutral-500 tabular-nums">{fmtDistance(currentRadius)}</span>
          </div>
          <input
            type="range"
            min={100}
            max={10000}
            step={50}
            value={currentRadius}
            onChange={e => setLocalRadius(Number(e.target.value))}
            className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
          />
          <div className="flex justify-between text-xs text-neutral-400 mt-1">
            <span>
              {fmtDistance(100)} ({t('settingsPage.map.radiusMinHint')})
            </span>
            <span>
              {fmtDistance(10000)} ({t('settingsPage.map.radiusMaxHint')})
            </span>
          </div>
          <p className="text-xs text-neutral-400 mt-2">{t('settingsPage.map.radiusDescription')}</p>
          {radiusDirty && (
            <button
              onClick={() => radiusMut.mutate(currentRadius)}
              disabled={radiusMut.isPending}
              className="mt-3 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
            >
              {radiusMut.isPending ? t('settingsPage.saving') : t('settingsPage.map.saveRadius')}
            </button>
          )}
        </div>

        <div className="mt-4">
          <div className="flex items-center justify-between mb-2">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('settingsPage.map.samplingInterval')}
            </label>
            <span className="text-sm text-neutral-500 tabular-nums">{fmtDistance(currentInterval)}</span>
          </div>
          <input
            type="range"
            min={10}
            max={100}
            step={5}
            value={currentInterval}
            onChange={e => setLocalInterval(Number(e.target.value))}
            className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
          />
          <div className="flex justify-between text-xs text-neutral-400 mt-1">
            <span>
              {fmtDistance(10)} ({t('settingsPage.map.intervalMinHint')})
            </span>
            <span>
              {fmtDistance(100)} ({t('settingsPage.map.intervalMaxHint')})
            </span>
          </div>
          <p className="text-xs text-neutral-400 mt-2">{t('settingsPage.map.intervalDescription')}</p>
        </div>
      </div>

      {/* ── Teleportation gaps ── */}
      <div className="border-t border-neutral-200 dark:border-neutral-700 pt-5">
        <h3 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300 mb-3">
          {t('settingsPage.map.teleportGaps')}
        </h3>
        <div className="flex items-center justify-between mb-1">
          <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('settingsPage.map.hideTeleportGaps')}
          </p>
          <Toggle
            checked={!!(currentFilterMap || currentFilterActivity)}
            onChange={() => {
              const next = !(currentFilterMap || currentFilterActivity)
              setLocalFilterMap(next)
              setLocalFilterActivity(next)
            }}
            aria-label={t('settingsPage.map.hideTeleportGaps')}
          />
        </div>
        <p className="text-xs text-neutral-400 mb-4">{t('settingsPage.map.teleportDescription')}</p>

        <div className="space-y-2 mb-4">
          <label className="flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              checked={currentFilterMap}
              onChange={e => setLocalFilterMap(e.target.checked)}
              className="h-4 w-4 rounded accent-accent-DEFAULT cursor-pointer"
            />
            <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('settingsPage.map.mapTracks')}</span>
          </label>
          <label className="flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              checked={currentFilterActivity}
              onChange={e => setLocalFilterActivity(e.target.checked)}
              className="h-4 w-4 rounded accent-accent-DEFAULT cursor-pointer"
            />
            <span className="text-sm text-neutral-700 dark:text-neutral-300">
              {t('settingsPage.map.activityDetailView')}
            </span>
          </label>
        </div>

        <div>
          <div className="flex items-center justify-between mb-2">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('settingsPage.map.minGapLength')}
            </label>
            <span className="text-sm text-neutral-500 tabular-nums">{fmtDistance(currentThreshold)}</span>
          </div>
          <input
            type="range"
            min={100}
            max={10000}
            step={100}
            value={currentThreshold}
            onChange={e => setLocalThreshold(Number(e.target.value))}
            className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
          />
          <div className="flex justify-between text-xs text-neutral-400 mt-1">
            <span>{fmtDistance(100)}</span>
            <span>{fmtDistance(10000)}</span>
          </div>
        </div>
      </div>

      {isDirty && (
        <button
          onClick={() =>
            updateHeatmapMut.mutate({
              sampling_interval_m: currentInterval,
              teleport_threshold_m: currentThreshold,
              teleport_filter_map: currentFilterMap,
              teleport_filter_activity: currentFilterActivity,
            })
          }
          disabled={updateHeatmapMut.isPending}
          className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {updateHeatmapMut.isPending ? t('settingsPage.saving') : t('settingsPage.save')}
        </button>
      )}

      {updateHeatmapMut.isError && (
        <p className="text-sm text-rose-500">
          {t('settingsPage.errorPrefix')}{' '}
          {updateHeatmapMut.error instanceof Error ? updateHeatmapMut.error.message : t('settingsPage.unknownError')}
        </p>
      )}
    </SettingsSection>
  )
}

function ImportSettingsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const { isAdmin } = useUser()
  const unitFormatters = useUnitFormatters()
  const { data: settings } = useQuery({
    queryKey: ['import-settings'],
    queryFn: getImportSettings,
  })
  const mut = useMutation({
    mutationFn: updateImportSettings,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['import-settings'] }),
  })

  const [phashBackfillPending, setPhashBackfillPending] = useState(false)

  async function handlePhashBackfill() {
    setPhashBackfillPending(true)
    try {
      const result = await backfillPhash()
      if (result.status === 'already_running') {
        addToast({
          type: 'info',
          title: t('settingsPage.import.phashAlreadyRunning'),
          message: t('settingsPage.import.progressInHeader'),
        })
      } else if ((result.queued ?? 0) === 0) {
        addToast({ type: 'success', title: t('settingsPage.import.allPhotosHavePhash') })
      } else {
        addToast({
          type: 'info',
          title: t('settingsPage.import.phashBackfillStarted'),
          message: t('settingsPage.import.phashBackfillQueued', { count: result.queued }),
        })
      }
    } catch {
      addToast({ type: 'error', title: t('settingsPage.import.phashBackfillFailed'), duration: 0 })
    } finally {
      setPhashBackfillPending(false)
    }
  }

  const { settings: enrichSettings, mutation: enrichMut } = useEnrichmentSettings()

  const s: ImportSettings = settings ?? {
    conflict_strategy: 'enrich_missing',
    gps_duplicate_threshold: 75,
    fusion_time_window_min: 30,
  }
  const hausdorff = enrichSettings?.route_duplicate_hausdorff_m ?? 100
  const lengthDiff = enrichSettings?.route_duplicate_length_diff_km ?? 0.5
  const phashBits = enrichSettings?.phash_threshold_bits ?? 3

  // Local state for all sliders — visual feedback during drag, commit on release
  const [localGpsDup, setLocalGpsDup] = useState(s.gps_duplicate_threshold)
  const [localFusionMin, setLocalFusionMin] = useState(s.fusion_time_window_min)
  const [localHausdorff, setLocalHausdorff] = useState(hausdorff)
  const [localLengthDiff, setLocalLengthDiff] = useState(lengthDiff)
  const [localPhashBits, setLocalPhashBits] = useState(phashBits)
  const fmtDistance = unitFormatters.formatDistanceCompact

  useEffect(() => {
    setLocalGpsDup(s.gps_duplicate_threshold)
    setLocalFusionMin(s.fusion_time_window_min)
    setLocalHausdorff(hausdorff)
    setLocalLengthDiff(lengthDiff)
    setLocalPhashBits(phashBits)
  }, [s.gps_duplicate_threshold, s.fusion_time_window_min, hausdorff, lengthDiff, phashBits])

  return (
    <SettingsSection title={t('settingsPage.import.title')} className="space-y-5">
      {/* Konflikt-Strategie */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('settingsPage.import.defaultDuplicateBehavior')}
        </label>
        <select
          value={s.conflict_strategy}
          onChange={e => mut.mutate({ ...s, conflict_strategy: e.target.value as ConflictStrategy })}
          className="block w-full max-w-xs border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100"
        >
          {settingsConflictStrategyOptions(t).map(option => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.defaultDuplicateDescription')}</p>
      </div>

      {/* GPS-Duplikat-Schwellwert */}
      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.gpsDuplicateThreshold')}</span>
          <span className="tabular-nums font-mono">{localGpsDup} %</span>
        </div>
        <input
          type="range"
          min={60}
          max={95}
          step={5}
          value={localGpsDup}
          onChange={e => setLocalGpsDup(Number(e.target.value))}
          onPointerUp={() => mut.mutate({ ...s, gps_duplicate_threshold: localGpsDup })}
          onKeyUp={e => {
            if (e.key === 'ArrowLeft' || e.key === 'ArrowRight')
              mut.mutate({ ...s, gps_duplicate_threshold: localGpsDup })
          }}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>{t('settingsPage.import.gpsThresholdMin')}</span>
          <span>{t('settingsPage.import.gpsThresholdMax')}</span>
        </div>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.gpsDuplicateDescription')}</p>
      </div>

      {/* Zeitfenster Fusionserkennung */}
      <div className="space-y-2">
        <div className="flex items-center justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300">
          <span>{t('settingsPage.import.fusionTimeWindow')}</span>
          <span className="tabular-nums font-mono">{localFusionMin} min</span>
        </div>
        <input
          type="range"
          min={5}
          max={120}
          step={5}
          value={localFusionMin}
          onChange={e => setLocalFusionMin(Number(e.target.value))}
          onPointerUp={() => mut.mutate({ ...s, fusion_time_window_min: localFusionMin })}
          onKeyUp={e => {
            if (e.key === 'ArrowLeft' || e.key === 'ArrowRight')
              mut.mutate({ ...s, fusion_time_window_min: localFusionMin })
          }}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400">
          <span>{t('settingsPage.import.fusionWindowMin')}</span>
          <span>{t('settingsPage.import.fusionWindowMax')}</span>
        </div>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.fusionTimeDescription')}</p>
      </div>

      {/* Routen-Duplikaterkennung */}
      <div className="space-y-2 pt-2 border-t border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.import.routeDuplicateTitle')}
        </h3>
        <p className="text-xs text-neutral-400">{t('settingsPage.import.routeDuplicateDescription')}</p>
      </div>

      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.maxGpsDeviation')}</span>
          <span className="tabular-nums font-mono">{fmtDistance(localHausdorff)}</span>
        </div>
        <input
          type="range"
          min={10}
          max={200}
          step={10}
          value={localHausdorff}
          onChange={e => setLocalHausdorff(Number(e.target.value))}
          onPointerUp={() => enrichMut.mutate({ route_duplicate_hausdorff_m: localHausdorff })}
          onBlur={() => enrichMut.mutate({ route_duplicate_hausdorff_m: localHausdorff })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>
            {fmtDistance(10)} ({t('settingsPage.import.hausdorffMinHint')})
          </span>
          <span>
            {fmtDistance(200)} ({t('settingsPage.import.hausdorffMaxHint')})
          </span>
        </div>
      </div>

      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.maxLengthDifference')}</span>
          <span className="tabular-nums font-mono">{fmtDistance(localLengthDiff * 1000)}</span>
        </div>
        <input
          type="range"
          min={0.1}
          max={2}
          step={0.1}
          value={localLengthDiff}
          onChange={e => setLocalLengthDiff(Number(e.target.value))}
          onPointerUp={() => enrichMut.mutate({ route_duplicate_length_diff_km: localLengthDiff })}
          onBlur={() => enrichMut.mutate({ route_duplicate_length_diff_km: localLengthDiff })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>
            {fmtDistance(100)} ({t('settingsPage.import.lengthDiffMinHint')})
          </span>
          <span>
            {fmtDistance(2000)} ({t('settingsPage.import.lengthDiffMaxHint')})
          </span>
        </div>
      </div>

      {/* Foto-Duplikat-Erkennungsschwelle */}
      <div className="space-y-2 pt-2 border-t border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.import.photoDuplicateTitle')}
        </h3>
        <p className="text-xs text-neutral-400">{t('settingsPage.import.photoDuplicateDescription')}</p>
      </div>

      <div>
        <div className="flex justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          <span>{t('settingsPage.import.photoDuplicateThreshold')}</span>
          <span className="tabular-nums font-mono">{localPhashBits} Bits</span>
        </div>
        <input
          type="range"
          min={1}
          max={10}
          step={1}
          value={localPhashBits}
          onChange={e => setLocalPhashBits(Number(e.target.value))}
          onPointerUp={() => enrichMut.mutate({ phash_threshold_bits: localPhashBits })}
          onBlur={() => enrichMut.mutate({ phash_threshold_bits: localPhashBits })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT"
        />
        <div className="flex justify-between text-xs text-neutral-400 mt-1">
          <span>{t('settingsPage.import.phashMin')}</span>
          <span>{t('settingsPage.import.phashMax')}</span>
        </div>
        <p className="text-xs text-neutral-400 mt-1">{t('settingsPage.import.phashDefault')}</p>
      </div>

      {/* pHash Backfill — admin only */}
      {isAdmin && (
        <div className="pt-2 border-t border-neutral-100 dark:border-neutral-800/60">
          <div className="flex items-center gap-3">
            <button
              onClick={handlePhashBackfill}
              disabled={phashBackfillPending}
              className="cursor-pointer whitespace-nowrap px-4 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors min-w-[200px]"
            >
              {phashBackfillPending ? t('settingsPage.import.starting') : t('settingsPage.import.recomputePhash')}
            </button>
            <p className="text-xs text-neutral-400 dark:text-neutral-500">
              {t('settingsPage.import.phashBackfillDescription')}
            </p>
          </div>
        </div>
      )}
    </SettingsSection>
  )
}
