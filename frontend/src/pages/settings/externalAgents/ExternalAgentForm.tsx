import { type FormEvent, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { CatalogReadScope, ExternalAccess, ExternalAccessChange } from '@/api/agentAccess'
import { AgentReadScopesEditor, withName } from '@/components/AgentRightsEditor'
import { KeyExpiryField } from '@/components/apiKeys/KeyExpiryField'
import { defaultKeyExpiry, keyExpiryDays } from '@/components/apiKeys/keyExpiry'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { useAgentRightsCatalog } from '@/hooks/useAgentRightsCatalog'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { ExternalWriteRow } from './ExternalWriteRow'
import { defaultReadScopes, EXTERNAL_AGENTS_KEY as KEY, offersChanges } from './externalAgents'

interface ExternalAgentFormProps {
  /** The access to edit; without it the form creates one. */
  access?: ExternalAccess
  /** Its name, with an addition if another access has the same one. */
  label?: string
  isPending: boolean
  error: string | null
  onSubmit: (settings: ExternalAccessChange, expiresInDays: number | null) => void
  onClose: () => void
}

/**
 * Name and areas of an access, for a new one also how long its key is valid. A new access only reads, so what it may
 * change is set once it exists.
 */
export function ExternalAgentForm({ access, label, isPending, error, onSubmit, onClose }: ExternalAgentFormProps) {
  const { t } = useTranslation()
  const id = useId()
  const catalog = useAgentRightsCatalog()
  const [name, setName] = useState(access?.name ?? '')
  const [chosenScopes, setChosenScopes] = useState<string[] | null>(access?.read_scopes ?? null)
  const [writeScopes, setWriteScopes] = useState(access?.write_scopes ?? [])
  const [expiry, setExpiry] = useState(defaultKeyExpiry)

  const scopes = catalog.data?.read_scopes
  const readScopes = chosenScopes ?? (scopes ? defaultReadScopes(scopes) : [])
  const writeAreas = catalog.data?.external_write_areas ?? []
  // An older server instance does not name what may be changed.
  const canChooseWrites = access?.version !== undefined && writeAreas.length > 0
  const readable = new Set(readScopes)
  const expiresInDays = keyExpiryDays(expiry)
  const canSubmit =
    scopes !== undefined && name.trim() !== '' && (access !== undefined || expiresInDays !== undefined) && !isPending

  function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (!canSubmit || expiresInDays === undefined) return
    // An area can lose its function while the form is open. The editor then hides it, so it must not be sent.
    const missing = new Set(scopes.filter(scope => !scope.available).map(scope => scope.id))
    const read_scopes = readScopes.filter(scope => !missing.has(scope) || access?.read_scopes.includes(scope))
    const settings = { name: name.trim(), read_scopes }
    // Whatever the catalog says by now, a right that was taken away is sent, and only one the form still offers is added.
    const write_scopes = writeScopes.filter(
      scope =>
        read_scopes.includes(scope) && (access?.write_scopes?.includes(scope) || offersChanges(writeAreas, scope)),
    )
    onSubmit(access?.version ? { ...settings, write_scopes, version: access.version } : settings, expiresInDays)
  }

  // Changing needs reading. Once reading is off, changing does not come back with it.
  function changeReadScopes(next: string[]) {
    setChosenScopes(next)
    setWriteScopes(chosen => chosen.filter(scope => next.includes(scope)))
  }

  function renderWriteRow({ id: scope }: CatalogReadScope) {
    const area = writeAreas.find(entry => entry.id === scope)
    return (
      area && (
        <ExternalWriteRow
          area={area}
          stored={access?.write_scopes?.includes(scope) === true}
          readable={readable}
          checked={writeScopes.includes(scope)}
          disabled={isPending}
          onChange={checked => setWriteScopes(withName(writeScopes, scope, checked))}
        />
      )
    )
  }

  const writeNote = () => {
    if (canChooseWrites) return 'warning'
    if (access) return 'unknown'
    return writeAreas.length > 0 ? 'later' : undefined
  }
  const note = writeNote()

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
          {label !== access?.name && (
            <p className="mt-1 text-sm text-neutral-700 wrap-anywhere dark:text-neutral-300">{label}</p>
          )}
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
            onChange={changeReadScopes}
            disabled={isPending}
            {...(canChooseWrites && {
              heading: { title: t(`${KEY}.form.write.title`), description: t(`${KEY}.form.write.description`) },
              renderBelow: renderWriteRow,
            })}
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

        {scopes && note && (
          <p className="text-sm text-neutral-700 dark:text-neutral-300">{t(`${KEY}.form.write.${note}`)}</p>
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
