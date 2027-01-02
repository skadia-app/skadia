import { useTranslation } from 'react-i18next'
import type { CatalogReadScope, ExternalAccess, ExternalWriteArea } from '@/api/agentAccess'
import { KeyStatusBadge } from '@/components/apiKeys/KeyStatusBadge'
import { fmtDateTimeMedium } from '@/lib/format'
import { EXTERNAL_AGENTS_KEY as KEY, offersChanges } from './externalAgents'

const ACTION =
  'cursor-pointer rounded-lg border px-2 py-1.5 text-xs font-medium transition-colors pointer-coarse:py-2.5 sm:px-3 disabled:cursor-not-allowed disabled:opacity-50'
const NEUTRAL =
  'border-neutral-300 text-neutral-700 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800'

interface ExternalAgentRowProps {
  access: ExternalAccess
  /** Its name, with an addition if another access has the same one. */
  label: string
  /** Undefined until the catalog is loaded; the row does not depend on it. */
  scopes?: CatalogReadScope[]
  writeAreas?: ExternalWriteArea[]
  apiKeysEnabled: boolean
  /** The current state is being loaded for editing. */
  isOpeningEdit: boolean
  onEdit: () => void
  onRenew: () => void
  onEnd: () => void
}

export function ExternalAgentRow({
  access,
  label,
  scopes,
  writeAreas,
  apiKeysEnabled,
  isOpeningEdit,
  onEdit,
  onRenew,
  onEnd,
}: ExternalAgentRowProps) {
  const { t } = useTranslation()
  const working = access.status === 'active'

  const readable = access.read_scopes.flatMap(id => {
    const scope = scopes?.find(entry => entry.id === id)
    // An option has no effect while its area is closed.
    if (scope?.parent !== undefined && !access.read_scopes.includes(scope.parent)) return []
    const area = t(`components.agentRights.scopes.${id}.label`)
    return [scope?.available === false ? t(`${KEY}.list.areaUnavailable`, { area }) : area]
  })

  const changeable = access.write_scopes?.map(id => {
    const area = t(`components.agentRights.scopes.${id}.label`)
    return writeAreas && !offersChanges(writeAreas, id) ? t(`${KEY}.list.areaUnavailable`, { area }) : area
  })

  const expiry = !access.expires_at
    ? t(`${KEY}.list.noExpiry`)
    : t(`${KEY}.list.${access.status === 'expired' ? 'expiredOn' : 'expiresOn'}`, {
        date: fmtDateTimeMedium(access.expires_at),
      })
  const lastUsed = access.last_used_at
    ? t(`${KEY}.list.lastUsed`, { date: fmtDateTimeMedium(access.last_used_at) })
    : t(`${KEY}.list.neverUsed`)

  const actionName = (action: 'edit' | 'renew' | 'end') => `${t(`${KEY}.actions.${action}`)}: ${label}`

  return (
    <li className="space-y-3 p-3 sm:p-4">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="min-w-0 text-sm font-medium text-neutral-900 wrap-anywhere dark:text-neutral-100">{label}</h3>
          <KeyStatusBadge status={access.status} />
        </div>
        <p className="text-sm text-neutral-700 dark:text-neutral-300">
          {readable.length > 0
            ? t(`${KEY}.list.reads`, { areas: readable.join(', ') })
            : t(`${KEY}.list.readsPublicOnly`)}
        </p>
        {changeable && (
          <p className="text-sm text-neutral-700 dark:text-neutral-300">
            {changeable.length > 0
              ? t(`${KEY}.list.changes`, { areas: changeable.join(', ') })
              : t(`${KEY}.list.changesNothing`)}
          </p>
        )}
        <p className="flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-neutral-500 dark:text-neutral-400">
          <span>{lastUsed}</span>
          {access.key_prefix && (
            <>
              {access.status !== 'revoked' && <span>{expiry}</span>}
              <span className="font-mono">{`${access.key_prefix}…`}</span>
            </>
          )}
        </p>
      </div>
      {!working && apiKeysEnabled && (
        <p className="text-sm text-neutral-700 dark:text-neutral-300">{t(`${KEY}.list.${access.status}Hint`)}</p>
      )}
      <div className="flex flex-wrap gap-1.5 sm:gap-2">
        <button
          type="button"
          aria-label={actionName('edit')}
          aria-busy={isOpeningEdit}
          onClick={onEdit}
          className={`${ACTION} ${NEUTRAL} aria-busy:opacity-50`}
        >
          {t(`${KEY}.actions.edit`)}
        </button>
        <button
          type="button"
          aria-label={actionName('renew')}
          onClick={onRenew}
          disabled={!apiKeysEnabled}
          className={`${ACTION} ${working ? NEUTRAL : 'border-accent-DEFAULT text-accent-DEFAULT hover:bg-accent-DEFAULT/10'}`}
        >
          {t(`${KEY}.actions.renew`)}
        </button>
        <button
          type="button"
          aria-label={actionName('end')}
          onClick={onEnd}
          className={`${ACTION} border-transparent text-red-600 hover:bg-red-50 dark:text-red-400 dark:hover:bg-red-950/40`}
        >
          {t(`${KEY}.actions.end`)}
        </button>
      </div>
    </li>
  )
}
