import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

export function PathBanResult({ metres }: { metres?: number }) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  return (
    <p className="col-span-full text-xs font-medium text-amber-800 dark:text-amber-300">
      {t('routePlanner.pathBans.active')}{' '}
      {metres !== undefined &&
        (metres > 0
          ? t('routePlanner.pathBans.distance', { distance: formatDistanceCompact(metres) })
          : t('routePlanner.pathBans.none'))}
    </p>
  )
}
