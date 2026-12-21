import { useTranslation } from 'react-i18next'
import { buildSource, PROJECT_URL } from '@/lib/legalBuild'

export function SourceLink() {
  const { t } = useTranslation()
  const source = buildSource()
  return (
    <a className="text-accent-DEFAULT hover:underline" href={source ?? PROJECT_URL} target="_blank" rel="noreferrer">
      {source ? t('about.source') : t('about.project')}
    </a>
  )
}
