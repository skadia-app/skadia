import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { ModalShell } from '@/components/ui/ModalShell'

// The email language of the account decides the language of the export files.
const STRAVA_EMAIL_SETTINGS_URL = 'https://www.strava.com/settings/email'

function EmailSettingsLink() {
  const { t } = useTranslation()
  return (
    <a
      href={STRAVA_EMAIL_SETTINGS_URL}
      target="_blank"
      rel="noreferrer"
      className="text-sm text-accent-DEFAULT hover:underline"
    >
      {t('importsPage.sources.strava.language.settingsLink')}
    </a>
  )
}

/** Says before the import which export languages can be read. */
export function StravaLanguageNotice() {
  const { t } = useTranslation()
  return (
    <div className="rounded-lg border px-3 py-2 text-sm space-y-1 bg-neutral-50 dark:bg-neutral-800/50 border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400">
      <p>{t('importsPage.sources.strava.language.notice')}</p>
      <EmailSettingsLink />
    </div>
  )
}

/** Explains why an export was rejected and how to get a readable one. */
export function StravaLanguageModal({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation()
  const titleId = useId()
  return (
    <ModalShell onClose={onClose} maxWidth="max-w-md" ariaLabelledBy={titleId}>
      <div className="space-y-4">
        <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('importsPage.sources.strava.language.unsupportedTitle')}
        </h2>
        <div className="space-y-2 text-sm text-neutral-600 dark:text-neutral-400">
          <p>{t('importsPage.sources.strava.language.unsupportedBody')}</p>
          <p>{t('importsPage.sources.strava.language.unsupportedSteps')}</p>
          <EmailSettingsLink />
        </div>
        <div className="flex justify-end pt-2">
          <button
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
          >
            {t('common.close')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
