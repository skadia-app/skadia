import { useRef, useCallback } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useUser } from '@/providers/UserProvider'
import { useAccentColor, ACCENT_PALETTE, DEFAULT_ACCENT_COLOR, deriveAccentEntry } from '@/lib/accentColor'
import ColorPicker from '@/components/ColorPicker'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { getHotfolderSettings, updateHotfolderSettings } from '@/api/settings'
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
import Toggle from '@/components/Toggle'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { featureConfigured } from '@/lib/deploymentCapabilities'
import { useCapabilities } from '@/hooks/useCapabilities'
import { AutomatischeAnalysenSection } from '@/pages/settings/AnalysisSettingsSection'
import { PhotoPreviewSection } from '@/pages/settings/PhotoPreviewSection'
import { GeocodingFallbackSection, GeosearchOnlineSection } from '@/pages/settings/GeocodingSettingsSections'
import { SportSettingsSection } from '@/pages/settings/SportSettingsSection'
import { HeatmapSettingsSection } from '@/pages/settings/HeatmapSettingsSection'
import { ImportSettingsSection } from '@/pages/settings/ImportSettingsSection'

export { GeosearchOnlineSection }

export { PhotoPreviewSection }

export { AutomatischeAnalysenSection }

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
