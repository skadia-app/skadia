import { useTranslation } from 'react-i18next'
import type { useTagList } from '@/hooks/useTagList'

export function TagListStatus({
  status,
  disabled,
}: {
  status: ReturnType<typeof useTagList>['status']
  disabled?: boolean
}) {
  const { t } = useTranslation()
  if (status.loading)
    return (
      <p role="status" className="text-sm">
        {t('tagsPage.loading')}
      </p>
    )
  if (!status.failed) return null
  return (
    <div role="alert" className="text-sm">
      {t('map.locationMenu.tagsLoadError')}{' '}
      <button
        type="button"
        disabled={disabled}
        onClick={status.retry}
        className="cursor-pointer text-accent-DEFAULT hover:underline disabled:opacity-50"
      >
        {t('common.retry')}
      </button>
    </div>
  )
}
