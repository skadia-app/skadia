import { useTranslation } from 'react-i18next'
import type { APIKeyEntry } from '@/api/auth'

const CLASSES: Record<APIKeyEntry['status'], string> = {
  active: 'bg-green-500/10 text-green-600 dark:text-green-400',
  expired: 'bg-neutral-500/10 text-neutral-600 dark:text-neutral-400',
  revoked: 'bg-red-500/10 text-red-600 dark:text-red-400',
}

export function KeyStatusBadge({ status }: { status: APIKeyEntry['status'] }) {
  const { t } = useTranslation()
  return (
    <span className={`inline-flex items-center rounded px-2 py-0.5 text-xs font-medium ${CLASSES[status]}`}>
      {t(`account.apiKeys.status.${status}`)}
    </span>
  )
}
