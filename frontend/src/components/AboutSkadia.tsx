import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { SourceLink } from '@/components/SourceLink'
import { ThirdPartyNotices } from '@/components/ThirdPartyNotices'
import { legalBuild } from '@/lib/legalBuild'
import { RELIEF_NOTICE } from '@/lib/reliefNotice'

const link = 'text-accent-DEFAULT hover:underline focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

export function AboutSkadia({ showVersion = false }: { showVersion?: boolean }) {
  const { t } = useTranslation()
  const build = legalBuild()
  const [expanded, setExpanded] = useState(false)

  return (
    <div className="space-y-6 text-sm text-neutral-700 dark:text-neutral-300 [overflow-wrap:anywhere]">
      <SettingsSection title={showVersion ? t('about.title') : t('about.projectLicense')} className="p-4 sm:p-6">
        {showVersion && <p>{t('about.version', { version: build.version ?? t('about.local') })}</p>}
        <div className="flex flex-wrap gap-x-5 gap-y-2 font-medium">
          <SourceLink />
          <a className={link} href={build.changes} target="_blank" rel="noreferrer">
            {t('about.changes')}
          </a>
          <a className={link} href={build.documentation} target="_blank" rel="noreferrer">
            {t('about.documentation')}
          </a>
        </div>
        <div className="flex flex-wrap items-baseline gap-x-5 gap-y-2 border-t border-neutral-200 pt-4 dark:border-neutral-800">
          <span>{t('about.license')}</span>
          {build.license && (
            <a className={link} href={build.license} target="_blank" rel="noreferrer">
              {t('about.read')}
            </a>
          )}
        </div>
      </SettingsSection>

      <SettingsSection title={t('about.thirdParty')} className="p-4 sm:p-6">
        <div className="flex flex-wrap items-center gap-x-5 gap-y-3">
          {build.notices ? (
            <button
              type="button"
              aria-expanded={expanded}
              onClick={() => setExpanded(!expanded)}
              className="cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-1.5 font-medium text-white transition-colors hover:bg-accent-600 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
            >
              {expanded ? t('about.hide') : t('about.show')}
            </button>
          ) : (
            <p>{t('about.unavailable')}</p>
          )}
          {build.download && (
            <a className={link} href={build.download} download>
              {t('about.download')}
            </a>
          )}
        </div>
        {expanded && build.notices && <ThirdPartyNotices url={build.notices} />}
      </SettingsSection>

      <SettingsSection title={t('about.maps')} className="p-4 sm:p-6">
        <details>
          <summary className={`cursor-pointer ${link}`}>{t('about.credits')}</summary>
          <div className="mt-4 space-y-3 leading-relaxed">
            <p>{t('about.catalog')}</p>
            <div className="flex flex-wrap gap-x-5 gap-y-2">
              <a className={link} href="https://www.openstreetmap.org/copyright" target="_blank" rel="noreferrer">
                OpenStreetMap
              </a>
              <a
                className={link}
                href="https://opendatacommons.org/licenses/odbl/1-0/"
                target="_blank"
                rel="noreferrer"
              >
                ODbL 1.0
              </a>
            </div>
            <p>{t('about.assets')}</p>
            <p>{t('about.optional')}</p>
            <p lang="en">{RELIEF_NOTICE}</p>
          </div>
        </details>
      </SettingsSection>
    </div>
  )
}
