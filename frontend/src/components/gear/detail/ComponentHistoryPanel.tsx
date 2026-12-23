import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getComponentHistory, fetchGear } from '@/api/gear'
import type { ComponentAssignment } from '@/api/types'
import { formatDateShort } from './formatDate'

export default function ComponentHistoryPanel({ componentId }: { componentId: string }) {
  const { t, i18n } = useTranslation()
  const { data: history, isLoading } = useQuery({
    queryKey: ['component-history', componentId],
    queryFn: () => getComponentHistory(componentId),
  })

  // Resolve gear_id → human-readable name; gear-list is shared across query cache
  const { data: gearList } = useQuery({
    queryKey: ['gear-list'],
    queryFn: () => fetchGear(),
    staleTime: 60_000,
  })

  const gearName = (gearId: string) =>
    gearList ? (gearList.find(g => g.id === gearId)?.name ?? t('workshop.costs.fields.unknownGear')) : '…'

  if (isLoading) return <div className="text-xs text-neutral-400 mt-2">{t('gearPages.components.loadingHistory')}</div>

  if (!history || history.length === 0) {
    return <div className="text-xs text-neutral-400 mt-2">{t('gearPages.components.noTransferHistory')}</div>
  }

  return (
    <div className="mt-3 space-y-1">
      <div className="text-xs font-medium text-neutral-600 dark:text-neutral-300">
        {t('gearPages.components.transferHistory')}
      </div>
      {history.map((a: ComponentAssignment) => (
        <div key={a.id} className="flex items-center gap-2 text-xs text-neutral-500 dark:text-neutral-400">
          <span className="w-2 h-2 rounded-full bg-accent-400 flex-shrink-0" />
          <span className="font-medium text-neutral-700 dark:text-neutral-300">{gearName(a.gear_id)}</span>
          <span>
            {formatDateShort(a.installed_at, i18n.language)}
            {a.removed_at
              ? ` \u2013 ${formatDateShort(a.removed_at, i18n.language)}`
              : ` \u2013 ${t('gearPages.common.now')}`}
          </span>
        </div>
      ))}
    </div>
  )
}
