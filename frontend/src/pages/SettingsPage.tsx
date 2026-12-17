import { useCallback } from 'react'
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
import { type AdminSubTab, resolveAdminSubTab } from '@/pages/settings/adminSubTabs'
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
import { SettingsMobileNavigation, SettingsSidebar, type SettingsTab } from '@/pages/settings/SettingsNavigation'

export { GeosearchOnlineSection }

export { PhotoPreviewSection }

export { AutomatischeAnalysenSection }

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

  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('settingsPage.title')}</h1>

      <SettingsMobileNavigation
        activeTab={activeTab}
        activeAdminSection={activeAdminSection}
        isAdmin={isAdmin}
        setActiveTab={setActiveTab}
        setAdminSection={setAdminSection}
      />

      <div className="flex flex-col md:flex-row gap-8 items-start">
        <SettingsSidebar
          activeTab={activeTab}
          activeAdminSection={activeAdminSection}
          isAdmin={isAdmin}
          setActiveTab={setActiveTab}
          setAdminSection={setAdminSection}
        />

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
