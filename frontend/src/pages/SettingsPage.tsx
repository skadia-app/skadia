import { useCallback } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useUser } from '@/providers/UserProvider'
import FileSchemaSettings from '@/components/FileSchemaSettings'
import LLMSettingsPage from './LLMSettingsPage'
import ChatProfileSettings from '@/components/ChatProfileSettings'
import UserLLMModelSettings from '@/components/UserLLMModelSettings'
import AssistantAccessSettings from '@/components/AssistantAccessSettings'
import ChatWriteTrustSettings from '@/components/ChatWriteTrustSettings'
import AccountSettingsTab from '@/pages/settings/AccountSettingsTab'
import AdminSettingsTab from '@/pages/settings/AdminSettingsTab'
import { type AdminSubTab, resolveAdminSubTab } from '@/pages/settings/adminSubTabs'
import { ExternalAgentsSection } from '@/pages/settings/externalAgents/ExternalAgentsSection'
import { MLServiceSection } from '@/pages/settings/MLServiceSection'
import { SpeechLanguageSection } from '@/pages/settings/SpeechLanguageSection'
import { SpeechModelSection } from '@/pages/settings/SpeechModelSection'
import { NotificationSettingsSection } from '@/pages/settings/NotificationSettingsSection'
import { ValuePlausibilitySettingsSection } from '@/pages/settings/ValuePlausibilitySettingsSection'
import { UserCustomLayersSection } from '@/components/UserCustomLayersSection'
import AvailableRegions, { GeodataAdminHint } from '@/components/geodata/AvailableRegions'
import { featureConfigured } from '@/lib/deploymentCapabilities'
import { useCapabilities } from '@/hooks/useCapabilities'
import { ShortcutsSection } from '@/pages/settings/ShortcutsSection'
import { AutomatischeAnalysenSection } from '@/pages/settings/AnalysisSettingsSection'
import { PhotoPreviewSection } from '@/pages/settings/PhotoPreviewSection'
import { GeocodingFallbackSection, GeosearchOnlineSection } from '@/pages/settings/GeocodingSettingsSections'
import { HeatmapSettingsSection } from '@/pages/settings/HeatmapSettingsSection'
import { GarminConnectionPanel } from '@/components/garmin/GarminConnectionPanel'
import { ImportSettingsSection } from '@/pages/settings/ImportSettingsSection'
import { AboutSkadia } from '@/components/AboutSkadia'
import {
  resolveSettingsTab,
  SettingsMobileNavigation,
  SettingsSidebar,
  type SettingsTab,
} from '@/pages/settings/SettingsNavigation'
import { GeneralSettingsContent } from '@/pages/settings/GeneralSettingsContent'
import { HotfolderSettingsSection, useHotfolderSettings } from '@/pages/settings/HotfolderSettingsSection'

export { GeosearchOnlineSection }

export { PhotoPreviewSection }

export { AutomatischeAnalysenSection }

export default function SettingsPage() {
  const { t } = useTranslation()
  const { isAdmin } = useUser()
  const { data: capabilities } = useCapabilities()
  const [searchParams, setSearchParams] = useSearchParams()
  const activeTab = resolveSettingsTab(searchParams.get('tab'), isAdmin)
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

  const hotfolder = useHotfolderSettings(activeTab === 'import')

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

          {activeTab === 'shortcuts' && (
            <div role="tabpanel" id="settings-panel-shortcuts" aria-labelledby="settings-tab-shortcuts">
              <ShortcutsSection />
            </div>
          )}

          {activeTab === 'about' && (
            <div role="tabpanel" id="settings-panel-about" aria-labelledby="settings-tab-about">
              <AboutSkadia showVersion />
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
              {isAdmin && featureConfigured(capabilities, 'ml_service') && <SpeechModelSection />}
              <NotificationSettingsSection />
              <SpeechLanguageSection />
              <UserLLMModelSettings />
              <ChatProfileSettings />
              <AssistantAccessSettings />
              <ChatWriteTrustSettings />
              <ExternalAgentsSection />
            </div>
          )}

          {activeTab === 'general' && (
            <div
              role="tabpanel"
              id="settings-panel-general"
              aria-labelledby="settings-tab-general"
              className="space-y-8"
            >
              <GeneralSettingsContent />
            </div>
          )}

          {activeTab === 'import' && (
            <div role="tabpanel" id="settings-panel-import" aria-labelledby="settings-tab-import" className="space-y-8">
              {/* Hotfolder */}
              <HotfolderSettingsSection {...hotfolder} />

              {/* File storage */}
              <FileSchemaSettings />

              {/* Connection to the own Garmin account */}
              <GarminConnectionPanel place="settings" />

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
