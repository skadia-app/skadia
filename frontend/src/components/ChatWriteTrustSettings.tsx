import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  getChatWriteTrust,
  removeChatWriteTrustModel,
  setChatWriteTrustLevel,
  writeTrustErrorCode,
  WRITE_TRUST_INSTANCE_LIMIT,
  WRITE_TRUST_LEVELS,
  WRITE_TRUST_MODEL_CHANGED,
  WRITE_TRUST_MODEL_UNAVAILABLE,
  type ChatWriteTrust,
  type WriteTrustGrantLevel,
  type WriteTrustLevel,
} from '@/api/chat'
import { ModalShell } from '@/components/ui/ModalShell'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'

export const WRITE_TRUST_QUERY_KEY = ['chat-write-trust'] as const

const SAVE_ERROR_KEYS: Record<string, string> = {
  [WRITE_TRUST_INSTANCE_LIMIT]: 'components.chatWriteTrustSettings.toasts.instanceLimit',
  [WRITE_TRUST_MODEL_UNAVAILABLE]: 'components.chatWriteTrustSettings.toasts.modelUnavailable',
  [WRITE_TRUST_MODEL_CHANGED]: 'components.chatWriteTrustSettings.toasts.modelChanged',
}

// A grant names the model the user saw; revoking to ask may do so as well.
type LevelChange =
  | { level: 'ask'; identityHash: string | null }
  | { level: WriteTrustGrantLevel; identityHash: string; confirmAutoAll: boolean }

function levelRank(level: WriteTrustLevel): number {
  return WRITE_TRUST_LEVELS.indexOf(level)
}

export default function ChatWriteTrustSettings() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  // Identity hash of the model the user was shown while the auto_all warning is
  // open; null while it is closed.
  const [confirmingAutoAll, setConfirmingAutoAll] = useState<string | null>(null)

  const { data, isLoading, isError } = useQuery({
    queryKey: WRITE_TRUST_QUERY_KEY,
    queryFn: () => getChatWriteTrust(),
  })

  const onSaved = (saved: ChatWriteTrust) => {
    queryClient.setQueryData(WRITE_TRUST_QUERY_KEY, saved)
  }

  const onFailed = (err: unknown) => {
    const code = writeTrustErrorCode(err)
    // The stored state may have changed under us (cap lowered, model switched).
    void queryClient.invalidateQueries({ queryKey: WRITE_TRUST_QUERY_KEY })
    const messageKey = SAVE_ERROR_KEYS[code] ?? 'components.chatWriteTrustSettings.toasts.saveFailed'
    addToast({ type: 'error', title: t(messageKey), duration: 0 })
  }

  const levelMutation = useMutation({
    mutationFn: (change: LevelChange) =>
      change.level === 'ask'
        ? setChatWriteTrustLevel('ask', change.identityHash)
        : setChatWriteTrustLevel(change.level, change.identityHash, change.confirmAutoAll),
    onSuccess: onSaved,
    onError: onFailed,
    onSettled: () => setConfirmingAutoAll(null),
  })

  const removeMutation = useMutation({
    mutationFn: removeChatWriteTrustModel,
    onSuccess: onSaved,
    onError: () => {
      void queryClient.invalidateQueries({ queryKey: WRITE_TRUST_QUERY_KEY })
      addToast({ type: 'error', title: t('components.chatWriteTrustSettings.toasts.removeFailed'), duration: 0 })
    },
  })

  const busy = levelMutation.isPending || removeMutation.isPending
  const levelLabel = (level: WriteTrustLevel) => t(`components.chatWriteTrustSettings.levels.${level}.label`)

  const selectLevel = (level: WriteTrustLevel) => {
    if (!data || level === data.level) return
    if (level === 'ask') {
      levelMutation.mutate({ level, identityHash: data.active_identity_hash })
      return
    }
    // Without an active model the levels are not offered; a grant needs the hash.
    if (!data.active_identity_hash) return
    if (level === 'auto_all') {
      setConfirmingAutoAll(data.active_identity_hash)
      return
    }
    levelMutation.mutate({ level, identityHash: data.active_identity_hash, confirmAutoAll: false })
  }

  return (
    <SettingsSection
      title={t('components.chatWriteTrustSettings.title')}
      description={t('components.chatWriteTrustSettings.description')}
      className="space-y-5"
    >
      {isLoading && <p className="text-sm text-neutral-500">{t('common.loading')}</p>}
      {isError && (
        <p role="alert" className="text-sm text-red-500 dark:text-red-400">
          {t('components.chatWriteTrustSettings.loadError')}
        </p>
      )}

      {data && (
        <>
          {data.active_model_label === null ? (
            <p className="rounded-lg border border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-2 text-sm text-neutral-700 dark:text-neutral-300">
              {t('components.chatWriteTrustSettings.noModel')}
            </p>
          ) : (
            <>
              <fieldset className="space-y-2" disabled={busy}>
                <legend className="text-sm text-neutral-700 dark:text-neutral-300">
                  {t('components.chatWriteTrustSettings.levelLegend', { model: data.active_model_label })}
                </legend>
                {WRITE_TRUST_LEVELS.map(level => {
                  const allowed = levelRank(level) <= levelRank(data.max_level)
                  return (
                    <label
                      key={level}
                      className={`flex items-start gap-3 rounded-lg border px-3 py-2 ${
                        data.level === level
                          ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
                          : 'border-neutral-200 dark:border-neutral-700'
                      } ${allowed ? 'cursor-pointer' : 'cursor-not-allowed opacity-60'}`}
                    >
                      <input
                        type="radio"
                        name="chat-write-trust-level"
                        className="mt-1 accent-accent-DEFAULT"
                        checked={data.level === level}
                        disabled={!allowed}
                        onChange={() => selectLevel(level)}
                      />
                      <span className="min-w-0">
                        <span className="block text-sm font-medium text-neutral-900 dark:text-neutral-100">
                          {levelLabel(level)}
                        </span>
                        <span className="block text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
                          {t(`components.chatWriteTrustSettings.levels.${level}.description`)}
                        </span>
                        {!allowed && (
                          <span className="block text-xs text-amber-700 dark:text-amber-400 mt-0.5">
                            {t('components.chatWriteTrustSettings.levelNotAllowed')}
                          </span>
                        )}
                      </span>
                    </label>
                  )
                })}
              </fieldset>

              <div className="space-y-1 text-sm text-neutral-600 dark:text-neutral-400">
                <p>{t('components.chatWriteTrustSettings.maxLevel', { level: levelLabel(data.max_level) })}</p>
                <p>
                  {t('components.chatWriteTrustSettings.effectiveLevel', { level: levelLabel(data.effective_level) })}
                </p>
                {data.inactive_reason === 'instance_limit' && (
                  <p className="text-amber-700 dark:text-amber-400">
                    {t('components.chatWriteTrustSettings.reasons.instance_limit', {
                      level: levelLabel(data.max_level),
                    })}
                  </p>
                )}
                {data.inactive_reason === 'foreign_content' && (
                  <p className="text-amber-700 dark:text-amber-400">
                    {t('components.chatWriteTrustSettings.reasons.foreign_content')}
                  </p>
                )}
              </div>
            </>
          )}

          <div className="space-y-2">
            <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t('components.chatWriteTrustSettings.models.title')}
            </h3>
            {data.models.length === 0 ? (
              <p className="text-sm text-neutral-500 dark:text-neutral-400">
                {t('components.chatWriteTrustSettings.models.empty')}
              </p>
            ) : (
              <ul className="divide-y divide-neutral-100 dark:divide-neutral-800 rounded-lg border border-neutral-200 dark:border-neutral-800">
                {data.models.map(model => (
                  <li key={model.identity_hash} className="flex items-center justify-between gap-3 px-3 py-2">
                    <div className="min-w-0">
                      <div className="truncate text-sm text-neutral-900 dark:text-neutral-100">
                        {model.model_label}
                        {model.active && (
                          <span className="ml-2 rounded-full bg-accent-DEFAULT/10 px-2 py-0.5 text-xs text-accent-DEFAULT">
                            {t('components.chatWriteTrustSettings.models.active')}
                          </span>
                        )}
                      </div>
                      <div className="text-xs text-neutral-500 dark:text-neutral-400">{levelLabel(model.level)}</div>
                    </div>
                    <button
                      type="button"
                      disabled={busy}
                      aria-label={t('components.chatWriteTrustSettings.models.removeAria', {
                        model: model.model_label,
                      })}
                      onClick={() => removeMutation.mutate(model.identity_hash)}
                      className="shrink-0 rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1 text-xs text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                    >
                      {t('components.chatWriteTrustSettings.models.remove')}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </div>
        </>
      )}

      {confirmingAutoAll && data?.active_model_label && (
        <ModalShell onClose={() => setConfirmingAutoAll(null)} maxWidth="max-w-md">
          <div className="space-y-4">
            <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('components.chatWriteTrustSettings.dialog.title')}
            </h2>
            <p className="text-sm text-neutral-700 dark:text-neutral-300">
              {t('components.chatWriteTrustSettings.dialog.intro', { model: data.active_model_label })}
            </p>
            <ul className="list-disc space-y-1 pl-5 text-sm text-neutral-600 dark:text-neutral-400">
              <li>{t('components.chatWriteTrustSettings.dialog.pointDelete')}</li>
              <li>{t('components.chatWriteTrustSettings.dialog.pointLimits')}</li>
              <li>{t('components.chatWriteTrustSettings.dialog.pointForeign')}</li>
              <li>{t('components.chatWriteTrustSettings.dialog.pointUndo')}</li>
            </ul>
            <div className="flex justify-end gap-2 pt-2">
              <button
                type="button"
                onClick={() => setConfirmingAutoAll(null)}
                disabled={levelMutation.isPending}
                className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-50 transition-colors"
              >
                {t('common.cancel')}
              </button>
              <button
                type="button"
                onClick={() =>
                  levelMutation.mutate({ level: 'auto_all', identityHash: confirmingAutoAll, confirmAutoAll: true })
                }
                disabled={levelMutation.isPending}
                className="cursor-pointer rounded-lg px-4 py-2 text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50 transition-colors"
              >
                {t('components.chatWriteTrustSettings.dialog.confirm')}
              </button>
            </div>
          </div>
        </ModalShell>
      )}
    </SettingsSection>
  )
}
