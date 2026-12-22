import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getMLStatus } from '@/api/ml'

export function MLServiceSection() {
  const { t } = useTranslation()

  const { data: mlStatus } = useQuery({
    queryKey: ['ml-status'],
    queryFn: getMLStatus,
    refetchInterval: 30_000,
  })

  const isAvailable = mlStatus?.available ?? false

  return (
    <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
            {t('settings.mlService.title')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('settings.mlService.description')}</p>
        </div>
        <span
          className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium flex-shrink-0 ${
            isAvailable
              ? 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400'
              : 'bg-neutral-100 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400'
          }`}
        >
          <span className={`h-2 w-2 rounded-full ${isAvailable ? 'bg-emerald-500' : 'bg-neutral-400'}`} />
          {isAvailable ? t('settings.mlService.available') : t('settings.mlService.unavailable')}
        </span>
      </div>
    </section>
  )
}
