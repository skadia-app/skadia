import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { mutedClass, primaryClass, secondaryClass } from '@/components/gear/workshop/controls'
import { LoadFailed, Loading } from '@/components/gear/workshop/readState'
import type { useActivitiesListing } from './useActivitiesListing'

interface Props {
  listing: Pick<ReturnType<typeof useActivitiesListing>, 'emptyState' | 'retryLoad' | 'resetListFilters'>
}

/** What the activity list says while it has no rows. */
export function ActivityListState({ listing }: Props) {
  const { t } = useTranslation()
  const { emptyState, retryLoad, resetListFilters } = listing

  if (emptyState === 'loading') return <Loading text={t('activities.page.loading')} className="justify-center" />
  if (emptyState === 'error') {
    return <LoadFailed onRetry={retryLoad} text={t('activities.page.loadFailed')} className="justify-center" />
  }
  const noMatch = emptyState === 'noMatch'
  return (
    <div className="flex flex-col items-center gap-3 text-center">
      <p className={mutedClass}>{t(noMatch ? 'activities.page.noMatches' : 'activities.page.empty')}</p>
      {noMatch ? (
        <button type="button" className={secondaryClass} onClick={resetListFilters}>
          {t('activityOperations.filters.reset')}
        </button>
      ) : (
        <Link to="/imports?view=import" className={primaryClass}>
          {t('activities.page.importLink')}
        </Link>
      )}
    </div>
  )
}
