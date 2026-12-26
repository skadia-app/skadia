import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { ADMIN_ENCRYPTION_KEY } from '@/lib/queryKeys'
import { fetchEncryptionUsage, type EncryptionUsage, type KeyUsage, type UnusableStore } from '@/api/encryption'

const NOTICE_CLASS =
  'rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200'
const HEADING_CLASS = 'text-sm font-medium text-neutral-900 dark:text-neutral-100'
const HINT_CLASS = 'text-sm text-neutral-500 dark:text-neutral-400'

export function EncryptionSection() {
  const { t } = useTranslation()
  const { data, isError, refetch } = useQuery({
    queryKey: ADMIN_ENCRYPTION_KEY,
    queryFn: fetchEncryptionUsage,
    // An administrator removes keys because of these numbers, so none is shown from
    // before, also not after an error.
    staleTime: 0,
    gcTime: 0,
    refetchInterval: query => (query.state.data?.can_store && !query.state.data.settled ? 30_000 : false),
  })

  return (
    <SettingsSection
      title={t('settings.adminSystem.encryption.title')}
      description={t('settings.adminSystem.encryption.description')}
    >
      {isError ? (
        <div className="flex flex-wrap items-center gap-3">
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {t('settings.adminSystem.encryption.loadFailed')}
          </p>
          <button
            type="button"
            onClick={() => refetch()}
            className="rounded text-sm text-accent-DEFAULT hover:underline cursor-pointer focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
          >
            {t('common.retry')}
          </button>
        </div>
      ) : data ? (
        <Usage usage={data} />
      ) : (
        <p className={HINT_CLASS}>{t('settings.adminSystem.loading')}</p>
      )}
    </SettingsSection>
  )
}

function Usage({ usage }: { usage: EncryptionUsage }) {
  const { t } = useTranslation()
  const current = usage.keys.find(key => key.current)
  const missing = usage.unusable.filter(store => store.no_key > 0)
  const earlier = usage.keys.filter(key => !key.current)
  const unused = earlier.filter(key => key.values === 0)
  const progress = usage.settled
    ? usage.failing
      ? 'failed'
      : 'restartNeeded'
    : usage.failing
      ? 'failing'
      : 'converting'
  const isWarning = !usage.can_store || (usage.outdated > 0 && progress !== 'converting')
  return (
    <div className="space-y-4">
      <p className={isWarning ? NOTICE_CLASS : 'text-sm text-neutral-900 dark:text-neutral-100'}>
        {!usage.can_store
          ? t('settings.adminSystem.encryption.noKey')
          : usage.outdated === 0
            ? t('settings.adminSystem.encryption.upToDate')
            : t(`settings.adminSystem.encryption.${progress}`, { count: usage.outdated })}
      </p>
      {current && (
        <div className="space-y-2">
          <h3 className={HEADING_CLASS}>{t('settings.adminSystem.encryption.currentKey')}</h3>
          <Variables variables={current.variables} />
          {current.variables.some(({ name }) => name === 'ENCRYPTION_KEY_PREVIOUS') && (
            <p className={HINT_CLASS}>{t('settings.adminSystem.encryption.currentKeyRepeated')}</p>
          )}
        </div>
      )}
      {earlier.length > 0 && (
        <div className="space-y-2">
          <h3 className={HEADING_CLASS}>{t('settings.adminSystem.encryption.earlierKeys')}</h3>
          <ul className="space-y-3">
            {earlier
              .filter(key => key.values > 0)
              .map(({ variables, values }) => (
                <li key={variables.map(v => `${v.name}/${v.position ?? 0}`).join()}>
                  <Variables variables={variables} />
                  <p className={HINT_CLASS}>{t('settings.adminSystem.encryption.keyInUse', { count: values })}</p>
                </li>
              ))}
            {unused.length > 0 && (
              <li>
                <Variables variables={unused.flatMap(key => key.variables)} />
                <p className={HINT_CLASS}>
                  {t(
                    `settings.adminSystem.encryption.${usage.can_store && !usage.settled ? 'keyMaybeInUse' : 'keyUnused'}`,
                    { count: unused.length },
                  )}
                </p>
              </li>
            )}
          </ul>
        </div>
      )}
      {usage.unusable.length > 0 && (
        <div className="space-y-2">
          <h3 className={HEADING_CLASS}>{t('settings.adminSystem.encryption.unusable')}</h3>
          {missing.length > 0 && (
            <p className={HINT_CLASS}>
              {t('settings.adminSystem.encryption.addMissingKey', {
                revision: 'd80cdfd79c',
                variable: usage.can_store ? 'ENCRYPTION_KEY_PREVIOUS' : 'ENCRYPTION_KEY',
              })}
              {usage.can_store &&
                missing.some(({ store }) => store !== 'email_outbox') &&
                ` ${t('settings.adminSystem.encryption.otherwiseReenter')}`}
            </p>
          )}
          <ul className="space-y-3">
            {usage.unusable.map(store => (
              <Unusable key={store.store} item={store} canStore={usage.can_store} />
            ))}
          </ul>
        </div>
      )}
    </div>
  )
}

function Variables({ variables }: Pick<KeyUsage, 'variables'>) {
  const { t } = useTranslation()
  return (
    <p className="flex flex-wrap gap-x-3 text-sm text-neutral-900 dark:text-neutral-100">
      {variables.map(({ name, position }) => (
        <span key={`${name}/${position ?? 0}`} className="min-w-0">
          <code className="font-mono break-all">{name}</code>
          {position !== undefined && ` ${t('settings.adminSystem.encryption.position', { position })}`}
        </span>
      ))}
    </p>
  )
}

function Unusable({ item, canStore }: { item: UnusableStore; canStore: boolean }) {
  const { t } = useTranslation()
  const reasons = [
    { count: item.no_key, text: 'settings.adminSystem.encryption.reasons.noKey' as const },
    { count: item.misplaced, text: 'settings.adminSystem.encryption.reasons.misplaced' as const },
    { count: item.no_address, text: 'settings.adminSystem.encryption.reasons.noAddress' as const },
  ].filter(reason => reason.count > 0)
  return (
    <li>
      <p className="text-sm text-neutral-900 dark:text-neutral-100">
        {t(`settings.adminSystem.encryption.stores.${item.store}`)}
      </p>
      {reasons.map(({ count, text }) => (
        <p key={text} className={HINT_CLASS}>
          {t(text, { count })}
        </p>
      ))}
      {canStore && <p className={HINT_CLASS}>{t(`settings.adminSystem.encryption.reenter.${item.store}`)}</p>}
    </li>
  )
}
