import { useCallback, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { ADMIN_SUB_TABS, type AdminSubTab } from '@/pages/settings/adminSubTabs'

const PERSONAL_TABS = [
  { id: 'general', labelKey: 'settingsPage.tabs.general' },
  { id: 'konto', labelKey: 'settingsPage.tabs.account' },
  { id: 'import', labelKey: 'settingsPage.tabs.import' },
  { id: 'karte', labelKey: 'settingsPage.tabs.map' },
  { id: 'analysen', labelKey: 'settingsPage.tabs.analysis' },
  { id: 'ai', labelKey: 'settingsPage.tabs.ai' },
  { id: 'shortcuts', labelKey: 'settings.shortcuts.title' },
  { id: 'about', labelKey: 'about.title' },
] as const

export type SettingsTab = (typeof PERSONAL_TABS)[number]['id'] | 'admin'

export function resolveSettingsTab(value: string | null, isAdmin: boolean): SettingsTab {
  if (value === 'admin' && isAdmin) return 'admin'
  return PERSONAL_TABS.find(tab => tab.id === value)?.id ?? 'general'
}

interface SettingsNavigationProps {
  activeTab: SettingsTab
  activeAdminSection: AdminSubTab
  isAdmin: boolean
  setActiveTab: (tab: SettingsTab) => void
  setAdminSection: (section: AdminSubTab) => void
}

export function SettingsMobileNavigation({
  activeTab,
  activeAdminSection,
  isAdmin,
  setActiveTab,
  setAdminSection,
}: SettingsNavigationProps) {
  const { t } = useTranslation()
  const mobileSelectValue = activeTab === 'admin' && isAdmin ? `admin:${activeAdminSection}` : activeTab

  const handleMobileSelectChange = (value: string) => {
    if (value.startsWith('admin:')) {
      setAdminSection(value.slice('admin:'.length) as AdminSubTab)
    } else {
      setActiveTab(resolveSettingsTab(value, isAdmin))
    }
  }

  return (
    <div className="md:hidden">
      <select
        aria-label={t('settingsPage.tabs.ariaLabel')}
        value={mobileSelectValue}
        onChange={e => handleMobileSelectChange(e.target.value)}
        className="w-full rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
      >
        <optgroup label={t('settingsPage.title')}>
          {PERSONAL_TABS.map(tab => (
            <option key={tab.id} value={tab.id}>
              {t(tab.labelKey)}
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
  )
}

export function SettingsSidebar({
  activeTab,
  activeAdminSection,
  isAdmin,
  setActiveTab,
  setAdminSection,
}: SettingsNavigationProps) {
  const { t } = useTranslation()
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

  return (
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
            {PERSONAL_TABS.map((tab, idx) => {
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
                  {t(tab.labelKey)}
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
  )
}
