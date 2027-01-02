import { useEffect, useId, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Plus } from 'lucide-react'
import { ApiError } from '@/api/client'
import {
  createExternalAccess,
  endExternalAccess,
  type ExternalAccess,
  type ExternalAccessChange,
  type ExternalAccessList,
  type ExternalAccessSettings,
  getExternalAccesses,
  type IssuedExternalAccess,
  renewExternalAccessKey,
  updateExternalAccess,
} from '@/api/agentAccess'
import { KeyExpiryField } from '@/components/apiKeys/KeyExpiryField'
import { defaultKeyExpiry, keyExpiryDays } from '@/components/apiKeys/keyExpiry'
import ConfirmModal from '@/components/ConfirmModal'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { Spinner } from '@/components/ui/Spinner'
import { AGENT_RIGHTS_CATALOG_KEY, useAgentRightsCatalog } from '@/hooks/useAgentRightsCatalog'
import { useToast } from '@/lib/toast'
import { AgentChangeHistory } from './AgentChangeHistory'
import { AGENT_OPERATIONS_KEY, accessLabel, useKnownAccesses } from './agentChanges'
import { ExternalAgentForm } from './ExternalAgentForm'
import { ExternalAgentKeyDialog } from './ExternalAgentKeyDialog'
import { ExternalAgentRow } from './ExternalAgentRow'
import {
  EXTERNAL_ACCESSES_KEY as ACCESSES_KEY,
  EXTERNAL_AGENTS_KEY as KEY,
  externalAccessError,
  useExternalAccesses,
} from './externalAgents'
import { PendingAgentChanges } from './PendingAgentChanges'

// Offline a request fails at once. Paused, it would lock its dialog and run later unnoticed.
const NETWORK_MODE = 'always'

type OpenDialog =
  | { kind: 'create' }
  | { kind: 'edit'; access: ExternalAccess; outdated?: boolean }
  | { kind: 'renew' | 'end'; access: ExternalAccess }
  | { kind: 'key'; title: string; secret: string }

const sameAreas = (a: string[], b: string[]) => a.length === b.length && a.every(area => b.includes(area))

/**
 * Agent programs outside Skadia: the changes that wait for the user, what each access may read and change, the key it
 * connects with, and what the programs changed.
 */
export function ExternalAgentsSection() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const expiryId = useId()
  const contentRef = useRef<HTMLDivElement>(null)
  const [dialog, setDialog] = useState<OpenDialog | null>(null)
  const [expiry, setExpiry] = useState(defaultKeyExpiry)
  const focusSection = useRef(false)
  const wasOpen = useRef(false)
  const catalog = useAgentRightsCatalog()
  const { data, isError, refetch, isFetching } = useExternalAccesses()
  const known = useKnownAccesses()
  const label = (access: ExternalAccess) => accessLabel(access, known, t)

  const refresh = () => queryClient.invalidateQueries({ queryKey: ACCESSES_KEY })
  // A refusal usually means that this page is out of date.
  const onError = () => {
    void refresh()
    void queryClient.invalidateQueries({ queryKey: AGENT_RIGHTS_CATALOG_KEY })
  }

  // The key goes only into the open dialog. As the result of a mutation it would stay in the mutation cache.
  const showKey = ({ access, key }: IssuedExternalAccess, titleKey: 'created' | 'renewed') =>
    setDialog({ kind: 'key', title: t(`${KEY}.connect.${titleKey}`, { name: label(access) }), secret: key })

  const create = useMutation({
    networkMode: NETWORK_MODE,
    mutationFn: async (payload: ExternalAccessSettings & { expires_in_days: number | null }) =>
      showKey(await createExternalAccess(payload), 'created'),
    onSuccess: refresh,
    onError,
  })
  const renew = useMutation({
    networkMode: NETWORK_MODE,
    mutationFn: async ({ id, expires_in_days }: { id: string; expires_in_days: number | null }) =>
      showKey(await renewExternalAccessKey(id, { expires_in_days }), 'renewed'),
    onSuccess: refresh,
    onError,
  })
  async function loadAccesses() {
    const list = await getExternalAccesses()
    queryClient.setQueryData<ExternalAccessList>(ACCESSES_KEY, list)
    return list
  }
  // Saving replaces name and areas, so the form starts from the current state: an area switched off elsewhere must not
  // come back with a new name.
  const openEdit = useMutation({
    networkMode: NETWORK_MODE,
    // Asks the server directly: the cached list counts as fresh for minutes.
    mutationFn: async (_id: string) => loadAccesses(),
  })
  const startEdit = (id: string) =>
    // Callbacks of this call are dropped when another dialog is opened first.
    openEdit.mutate(id, {
      onSuccess: list => {
        const access = list.accesses.find(item => item.id === id)
        if (access) return open({ kind: 'edit', access })
        contentRef.current?.focus()
        addToast({ type: 'error', title: t(`${KEY}.errors.access_not_found`), duration: 0 })
      },
      onError: () => addToast({ type: 'error', title: t(`${KEY}.loadError`), duration: 0 }),
    })
  const update = useMutation({
    networkMode: NETWORK_MODE,
    mutationFn: async ({ access, settings }: { access: ExternalAccess; settings: ExternalAccessChange }) => {
      try {
        return { saved: await updateExternalAccess(access.id, settings) }
      } catch (error) {
        if (!(error instanceof ApiError && error.json?.code === 'access_changed')) throw error
        // Nothing was stored. The form starts again from what is stored now.
        const current = (await loadAccesses()).accesses.find(item => item.id === access.id)
        if (!current) throw new ApiError(404, '', { code: 'access_not_found' })
        return { current }
      }
    },
    onSuccess: ({ saved, current }, { access, settings }) => {
      if (current) return setDialog({ kind: 'edit', access: current, outdated: true })
      queryClient.setQueryData<ExternalAccessList>(
        ACCESSES_KEY,
        list => list && { ...list, accesses: list.accesses.map(item => (item.id === saved.id ? saved : item)) },
      )
      setDialog(null)
      // An older server instance stores name and readable areas, but ignores what may be changed.
      const unconfirmed =
        settings.write_scopes !== undefined &&
        saved.write_scopes === undefined &&
        !sameAreas(settings.write_scopes, access.write_scopes ?? [])
      addToast(
        unconfirmed
          ? {
              type: 'warning',
              title: t(`${KEY}.toasts.writeUnconfirmed.title`),
              message: t(`${KEY}.toasts.writeUnconfirmed.message`),
              duration: 0,
            }
          : { type: 'success', title: t(`${KEY}.toasts.saved`) },
      )
      void refresh()
    },
    onError,
  })
  const end = useMutation({
    networkMode: NETWORK_MODE,
    mutationFn: async (id: string) => {
      try {
        await endExternalAccess(id)
      } catch (error) {
        // Already ended elsewhere.
        if (!(error instanceof ApiError && error.status === 404)) throw error
      }
    },
    onSuccess: (_, id) => {
      queryClient.setQueryData<ExternalAccessList>(
        ACCESSES_KEY,
        list => list && { ...list, accesses: list.accesses.filter(access => access.id !== id) },
      )
      focusSection.current = true
      setDialog(null)
      addToast({ type: 'success', title: t(`${KEY}.toasts.ended`) })
      void refresh()
      void queryClient.invalidateQueries({ queryKey: AGENT_OPERATIONS_KEY })
    },
    onError,
  })

  // The button that opened the dialog can be gone or disabled by now; the focus then stays in this section.
  useEffect(() => {
    if (wasOpen.current && !dialog && (focusSection.current || document.activeElement === document.body)) {
      contentRef.current?.focus()
    }
    focusSection.current = false
    wasOpen.current = dialog !== null
  }, [dialog])

  function open(next: OpenDialog) {
    for (const mutation of [openEdit, create, renew, update, end]) mutation.reset()
    setExpiry(defaultKeyExpiry())
    setDialog(next)
  }
  const close = () => setDialog(null)
  const errorText = (error: unknown, issuing?: 'create' | 'renew') =>
    error ? externalAccessError(error, t, issuing) : null
  const errorLine = (text: string | null) =>
    text && (
      <p role="alert" className="text-sm text-red-600 dark:text-red-400">
        {text}
      </p>
    )

  const accesses = data?.accesses ?? []
  const limitReached = data !== undefined && accesses.length >= data.max_accesses
  const renewDays = keyExpiryDays(expiry)

  return (
    <SettingsSection title={t(`${KEY}.title`)} description={t(`${KEY}.description`)}>
      <PendingAgentChanges known={known} />

      {!data &&
        (isError ? (
          <div className="flex flex-wrap items-center gap-3">
            <p role="alert" className="text-sm text-red-500 dark:text-red-400">
              {t(`${KEY}.loadError`)}
            </p>
            <button
              type="button"
              onClick={() => void refetch()}
              disabled={isFetching}
              className="cursor-pointer text-sm text-accent-DEFAULT hover:underline disabled:cursor-not-allowed disabled:opacity-50"
            >
              {t('common.retry')}
            </button>
          </div>
        ) : (
          <Spinner />
        ))}

      {data && (
        <div ref={contentRef} tabIndex={-1} className="space-y-4 outline-none">
          {!data.api_keys_enabled && (
            <p
              role="status"
              className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200"
            >
              {t(`${KEY}.keysDisabled`)}
            </p>
          )}

          {accesses.length > 0 ? (
            <ul className="divide-y divide-neutral-100 rounded-lg border border-neutral-200 dark:divide-neutral-800/80 dark:border-neutral-800">
              {accesses.map(access => (
                <ExternalAgentRow
                  key={access.id}
                  access={access}
                  label={label(access)}
                  scopes={catalog.data?.read_scopes}
                  writeAreas={catalog.data?.external_write_areas}
                  apiKeysEnabled={data.api_keys_enabled}
                  isOpeningEdit={openEdit.isPending && openEdit.variables === access.id}
                  onEdit={() => startEdit(access.id)}
                  onRenew={() => open({ kind: 'renew', access })}
                  onEnd={() => open({ kind: 'end', access })}
                />
              ))}
            </ul>
          ) : (
            data.api_keys_enabled && (
              <p className="text-sm text-neutral-700 dark:text-neutral-300">{t(`${KEY}.empty`)}</p>
            )
          )}

          <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
            <button
              type="button"
              onClick={() => open({ kind: 'create' })}
              disabled={!data.api_keys_enabled || limitReached}
              className="inline-flex cursor-pointer items-center gap-1.5 rounded-lg bg-accent-DEFAULT px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Plus className="h-4 w-4" aria-hidden="true" />
              {t(`${KEY}.actions.create`)}
            </button>
            {accesses.length > 0 && (
              <p className="min-w-0 flex-1 basis-48 text-xs text-neutral-500 dark:text-neutral-400">
                {t(`${KEY}.${limitReached ? 'limitReached' : 'used'}`, {
                  used: accesses.length,
                  max: data.max_accesses,
                })}
              </p>
            )}
          </div>
        </div>
      )}

      <AgentChangeHistory known={known} />

      {dialog?.kind === 'create' && (
        <ExternalAgentForm
          isPending={create.isPending}
          error={errorText(create.error, 'create')}
          onSubmit={(settings, expires_in_days) => create.mutate({ ...settings, expires_in_days })}
          onClose={close}
        />
      )}
      {dialog?.kind === 'edit' && (
        <ExternalAgentForm
          key={dialog.access.version}
          access={dialog.access}
          label={label(dialog.access)}
          isPending={update.isPending}
          error={errorText(update.error) ?? (dialog.outdated ? t(`${KEY}.errors.access_changed`) : null)}
          onSubmit={settings => update.mutate({ access: dialog.access, settings })}
          onClose={close}
        />
      )}
      {dialog?.kind === 'renew' && (
        <ConfirmModal
          title={t(`${KEY}.renew.title`)}
          message={t(`${KEY}.renew.${dialog.access.status === 'active' ? 'message' : 'messageInactive'}`, {
            name: label(dialog.access),
          })}
          confirmLabel={t(`${KEY}.renew.confirm`)}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          isPending={renew.isPending}
          confirmDisabled={renewDays === undefined}
          onConfirm={() =>
            renewDays !== undefined && renew.mutate({ id: dialog.access.id, expires_in_days: renewDays })
          }
          onClose={renew.isPending ? () => {} : close}
        >
          <KeyExpiryField id={expiryId} value={expiry} onChange={setExpiry} disabled={renew.isPending} />
          {errorLine(errorText(renew.error, 'renew'))}
        </ConfirmModal>
      )}
      {dialog?.kind === 'end' && (
        <ConfirmModal
          title={t(`${KEY}.end.title`)}
          message={[t(`${KEY}.end.message`, { name: label(dialog.access) }), t(`${KEY}.end.waiting`)]}
          confirmLabel={t(`${KEY}.end.confirm`)}
          isPending={end.isPending}
          onConfirm={() => end.mutate(dialog.access.id)}
          onClose={end.isPending ? () => {} : close}
        >
          {errorLine(errorText(end.error))}
        </ConfirmModal>
      )}
      {dialog?.kind === 'key' && <ExternalAgentKeyDialog title={dialog.title} secret={dialog.secret} onClose={close} />}
    </SettingsSection>
  )
}
