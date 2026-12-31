import { type FormEvent, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { ExternalAccess, ExternalAccessSettings } from '@/api/agentAccess'
import { AgentReadScopesEditor } from '@/components/AgentRightsEditor'
import { KeyExpiryField } from '@/components/apiKeys/KeyExpiryField'
import { defaultKeyExpiry, keyExpiryDays } from '@/components/apiKeys/keyExpiry'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { useAgentRightsCatalog } from '@/hooks/useAgentRightsCatalog'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { defaultReadScopes, EXTERNAL_AGENTS_KEY as KEY } from './externalAgents'

interface ExternalAgentFormProps {
  /** The access to edit; without it the form creates one. */
  access?: ExternalAccess
  isPending: boolean
  error: string | null
  onSubmit: (settings: ExternalAccessSettings, expiresInDays: number | null) => void
  onClose: () => void
}

/** Name and readable areas of an access, for a new one also how long its key is valid. */
export function ExternalAgentForm({ access, isPending, error, onSubmit, onClose }: ExternalAgentFormProps) {
  const { t } = useTranslation()
  const id = useId()
  const catalog = useAgentRightsCatalog()
  const [name, setName] = useState(access?.name ?? '')
  const [chosenScopes, setChosenScopes] = useState<string[] | null>(access?.read_scopes ?? null)
  const [expiry, setExpiry] = useState(defaultKeyExpiry)

  const scopes = catalog.data?.read_scopes
  const readScopes = chosenScopes ?? (scopes ? defaultReadScopes(scopes) : [])
  const expiresInDays = keyExpiryDays(expiry)
  const canSubmit =
    scopes !== undefined && name.trim() !== '' && (access !== undefined || expiresInDays !== undefined) && !isPending

  function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (!canSubmit || expiresInDays === undefined) return
    // An area can lose its function while the form is open. The editor then hides it, so it must not be sent.
    const missing = new Set(scopes.filter(scope => !scope.available).map(scope => scope.id))
    const read_scopes = readScopes.filter(scope => !missing.has(scope) || access?.read_scopes.includes(scope))
    onSubmit({ name: name.trim(), read_scopes }, expiresInDays)
  }

  return (
    <ModalShell
      onClose={isPending ? () => {} : onClose}
      maxWidth="max-w-2xl"
      className="w-[calc(100%-2rem)] max-h-[calc(100dvh-2rem)] overflow-y-auto p-4 sm:p-6"
      ariaLabelledBy={`${id}-title`}
    >
      <form onSubmit={handleSubmit} className="space-y-5">
        <div>
          <h2 id={`${id}-title`} className="text-lg font-semibold">
            {t(`${KEY}.form.${access ? 'editTitle' : 'createTitle'}`)}
          </h2>
          <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">{t(`${KEY}.dataNotice`)}</p>
        </div>

        <div className="space-y-1">
          <label htmlFor={`${id}-name`} className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t(`${KEY}.form.name`)}
          </label>
          <input
            id={`${id}-name`}
            type="text"
            value={name}
            onChange={e => setName(e.target.value)}
            placeholder={t(`${KEY}.form.namePlaceholder`)}
            maxLength={100}
            autoComplete="off"
            required
            disabled={isPending}
            className={AUTH_INPUT_CLASS}
          />
        </div>

        {scopes ? (
          <AgentReadScopesEditor
            scopes={scopes}
            value={readScopes}
            onChange={setChosenScopes}
            disabled={isPending}
            descriptions={{
              documents_text: t(`${KEY}.scopeDescriptions.documents_text`),
              sql: t(`${KEY}.scopeDescriptions.sql`),
            }}
          />
        ) : catalog.isError ? (
          <div className="flex flex-wrap items-center gap-3">
            <p role="alert" className="text-sm text-red-500 dark:text-red-400">
              {t('components.agentRights.loadError')}
            </p>
            <button
              type="button"
              onClick={() => void catalog.refetch()}
              disabled={catalog.isFetching}
              className="cursor-pointer text-sm text-accent-DEFAULT hover:underline disabled:cursor-not-allowed disabled:opacity-50"
            >
              {t('common.retry')}
            </button>
          </div>
        ) : (
          <Spinner />
        )}

        {!access && <KeyExpiryField id={`${id}-expiry`} value={expiry} onChange={setExpiry} disabled={isPending} />}

        {error && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {error}
          </p>
        )}

        <div className="flex flex-wrap justify-end gap-2 border-t border-neutral-100 pt-4 dark:border-neutral-800">
          <button
            type="button"
            onClick={onClose}
            disabled={isPending}
            className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-700 transition-colors hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-50 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="submit"
            disabled={!canSubmit}
            className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white transition-colors hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {access
              ? t(isPending ? 'common.saving' : 'common.save')
              : t(`${KEY}.${isPending ? 'form.creating' : 'actions.create'}`)}
          </button>
        </div>
      </form>
    </ModalShell>
  )
}
