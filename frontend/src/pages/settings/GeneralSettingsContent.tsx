import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useAccentColor, ACCENT_PALETTE, DEFAULT_ACCENT_COLOR, deriveAccentEntry } from '@/lib/accentColor'
import ColorPicker from '@/components/ColorPicker'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { WeatherSettings } from '@/components/WeatherSettings'
import { PhotoPreviewSection } from '@/pages/settings/PhotoPreviewSection'
import { SportSettingsSection } from '@/pages/settings/SportSettingsSection'

export function GeneralSettingsContent() {
  const { t } = useTranslation()
  const { accent, setAccent } = useAccentColor()

  return (
    <>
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
    </>
  )
}
