import { useTranslation } from 'react-i18next'

interface Props {
  part: 'children' | 'combinedTrack' | 'diving' | 'zones' | 'bestEfforts'
}

export function ActivityPartLoadError({ part }: Props) {
  const { t } = useTranslation()
  return (
    <p role="alert" className="text-sm text-red-600 dark:text-red-400">
      {t(`activityDetail.partLoadErrors.${part}`)}
    </p>
  )
}
