import { useTranslation } from 'react-i18next'
import { SkeletonRows } from './readState'

const block = 'rounded-lg bg-neutral-100 dark:bg-neutral-900'

/** The outline of an equipment page while it is being read: title, tabs and the first lists. */
export function PageSkeleton() {
  const { t } = useTranslation()
  return (
    <div role="status" className="space-y-6">
      <span className="sr-only">{t('gearPages.common.loadingGear')}</span>
      <div aria-hidden="true" className="animate-pulse space-y-6 motion-reduce:animate-none">
        <div className="flex items-center justify-between gap-4">
          <div className={`${block} h-8 w-44`} />
          <div className={`${block} h-8 w-36`} />
        </div>
        <div className={`${block} h-9 w-full max-w-xs`} />
      </div>
      <SkeletonRows rows={6} />
    </div>
  )
}
