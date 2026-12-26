import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertTriangle, Check, ChevronDown, ChevronRight, Copy, KeyRound, Plus, Trash2 } from 'lucide-react'
import { createMyAPIKey, getMyAPIKeys, revokeMyAPIKey, type APIKeyEntry, type CreateAPIKeyPayload } from '@/api/auth'
import { useUser } from '@/providers/UserProvider'
import { useToast } from '@/lib/toast'
import { fmtDateTime } from '@/lib/format'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { getAuthErrorMessage } from '@/pages/auth/errorMessages'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { ModalShell } from '@/components/ui/ModalShell'
import ConfirmModal from '@/components/ConfirmModal'

type PresetKey = 'uploadOnly' | 'readOnly' | 'uploadAndHealth' | 'custom'
type ExpiryOption = '30' | '90' | '365' | 'custom' | 'never'

const PRESET_SCOPES: Record<Exclude<PresetKey, 'custom'>, string[]> = {
  uploadOnly: ['activities:upload'],
  readOnly: ['activities:read', 'health:read', 'gear:read', 'routes:read', 'profile:read'],
  uploadAndHealth: ['activities:upload', 'health:write'],
}

const USER_SCOPE_GROUPS: ReadonlyArray<{ groupKey: string; scopes: string[] }> = [
  { groupKey: 'activities', scopes: ['activities:upload', 'activities:read', 'activities:write'] },
  { groupKey: 'health', scopes: ['health:read', 'health:write'] },
  { groupKey: 'gear', scopes: ['gear:read', 'gear:write'] },
  { groupKey: 'routes', scopes: ['routes:read', 'routes:write'] },
  { groupKey: 'profile', scopes: ['profile:read'] },
]

const ADMIN_SCOPES: readonly string[] = ['admin:ops', 'admin:full']

function scopeTranslationKey(scope: string): string {
  return scope.replace(':', '_')
}

function getAPIKeyErrorMessage(err: unknown): string {
  const code = err instanceof Error ? err.message.trim() : ''
  return getAuthErrorMessage(code && !code.includes(' ') ? code : 'internal_error')
}

function formatDateInputLocal(daysFromNow: number): string {
  const d = new Date(Date.now() + daysFromNow * 24 * 60 * 60 * 1000)
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${day}`
}

function buildCurlExample(key: string): string {
  const baseUrl =
    typeof window !== 'undefined' && window.location?.origin ? window.location.origin : 'https://skadia.example.com'
  return [
    `curl -X POST "${baseUrl}/api/v1/activities/upload" \\`,
    `  -H "Authorization: Bearer ${key}" \\`,
    `  -H "Idempotency-Key: upload-$(date +%s)" \\`,
    `  -F "file=@example-activity.fit"`,
  ].join('\n')
}

function StatusBadge({ status }: { status: APIKeyEntry['status'] }) {
  const { t } = useTranslation()
  const classes: Record<APIKeyEntry['status'], string> = {
    active: 'bg-green-500/10 text-green-600 dark:text-green-400',
    expired: 'bg-neutral-500/10 text-neutral-600 dark:text-neutral-400',
    revoked: 'bg-red-500/10 text-red-600 dark:text-red-400',
  }
  return (
    <span className={`inline-flex items-center rounded px-2 py-0.5 text-xs font-medium ${classes[status]}`}>
      {t(`account.apiKeys.status.${status}`)}
    </span>
  )
}

export default function ApiKeysSection() {
  const { t } = useTranslation()
  const { user } = useUser()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  const { data, isLoading, isError } = useQuery({
    queryKey: ['my-api-keys'],
    queryFn: getMyAPIKeys,
  })

  const apiKeysEnabled = data?.api_keys_enabled ?? true
  const keys = data?.api_keys ?? []
  const maxActiveKeys = data?.max_active_keys ?? 25
  const activeCount = data?.active_count ?? 0
  const isAdmin = user?.is_admin === true && (data ? data.available_scopes.includes('admin:ops') : true)

  // Create modal state
  const [createOpen, setCreateOpen] = useState(false)
  const [name, setName] = useState('')
  const [preset, setPreset] = useState<PresetKey>('uploadOnly')
  const [selectedScopes, setSelectedScopes] = useState<string[]>(PRESET_SCOPES.uploadOnly)
  const [expiryOption, setExpiryOption] = useState<ExpiryOption>('90')
  const [customDate, setCustomDate] = useState(() => formatDateInputLocal(30))
  const [adminFullConfirmed, setAdminFullConfirmed] = useState(false)

  // One-time reveal modal state
  const [revealedKey, setRevealedKey] = useState<string | null>(null)
  const [revealedName, setRevealedName] = useState('')
  const [copied, setCopied] = useState(false)
  const [curlExpanded, setCurlExpanded] = useState(false)
  const [revealAcknowledged, setRevealAcknowledged] = useState(false)

  // Revoke confirmation modal state
  const [revokeTarget, setRevokeTarget] = useState<APIKeyEntry | null>(null)

  const hasAdminFull = selectedScopes.includes('admin:full')
  const minCustomDate = useMemo(() => formatDateInputLocal(1), [])
  const maxCustomDate = useMemo(() => formatDateInputLocal(hasAdminFull ? 90 : 3650), [hasAdminFull])

  const createMutation = useMutation({
    mutationFn: (payload: CreateAPIKeyPayload) => createMyAPIKey(payload),
    onSuccess: res => {
      queryClient.invalidateQueries({ queryKey: ['my-api-keys'] })
      setCreateOpen(false)
      setRevealedKey(res.key)
      setRevealedName(res.api_key.name)
      setCopied(false)
      setCurlExpanded(false)
      setRevealAcknowledged(false)
      addToast({ type: 'success', title: t('account.apiKeys.toasts.created') })
    },
    onError: err => {
      addToast({ type: 'error', title: getAPIKeyErrorMessage(err), duration: 0 })
    },
  })

  const revokeMutation = useMutation({
    mutationFn: (id: string) => revokeMyAPIKey(id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['my-api-keys'] })
      setRevokeTarget(null)
      addToast({ type: 'success', title: t('account.apiKeys.toasts.revoked') })
    },
    onError: err => {
      addToast({ type: 'error', title: getAPIKeyErrorMessage(err), duration: 0 })
    },
  })

  function openCreateModal() {
    setName('')
    setPreset('uploadOnly')
    setSelectedScopes([...PRESET_SCOPES.uploadOnly])
    setExpiryOption('90')
    setCustomDate(formatDateInputLocal(30))
    setAdminFullConfirmed(false)
    setCreateOpen(true)
  }

  function applyPreset(next: PresetKey) {
    setPreset(next)
    if (next !== 'custom') {
      setSelectedScopes([...PRESET_SCOPES[next]])
      setAdminFullConfirmed(false)
    }
  }

  function toggleScope(scope: string) {
    setPreset('custom')
    const exists = selectedScopes.includes(scope)
    const next = exists ? selectedScopes.filter(s => s !== scope) : [...selectedScopes, scope]
    setSelectedScopes(next)
    if (!exists && scope === 'admin:full') {
      setAdminFullConfirmed(false)
      if (expiryOption === 'never' || expiryOption === '365') {
        setExpiryOption('90')
      }
      const max90 = formatDateInputLocal(90)
      if (customDate > max90) {
        setCustomDate(max90)
      }
    }
    if (exists && scope === 'admin:full') {
      setAdminFullConfirmed(false)
    }
  }

  function handleCreateSubmit(e: React.FormEvent) {
    e.preventDefault()
    const trimmedName = name.trim()
    if (!trimmedName || selectedScopes.length === 0) return
    if (hasAdminFull && !adminFullConfirmed) return

    const payload: CreateAPIKeyPayload = {
      name: trimmedName,
      scopes: selectedScopes,
    }

    if (expiryOption === '30' || expiryOption === '90' || expiryOption === '365') {
      payload.expires_in_days = Number(expiryOption)
    } else if (expiryOption === 'custom') {
      if (!customDate || customDate < minCustomDate || customDate > maxCustomDate) return
      const target = new Date(`${customDate}T23:59:59Z`)
      if (Number.isNaN(target.getTime())) return
      const nowMs = Date.now()
      const minMs = nowMs + 61 * 60 * 1000
      const maxMs = nowMs + (hasAdminFull ? 90 : 3650) * 24 * 60 * 60 * 1000 - 60 * 1000
      const clampedMs = Math.min(Math.max(target.getTime(), minMs), maxMs)
      payload.expires_at = new Date(clampedMs).toISOString()
    }

    createMutation.mutate(payload)
  }

  async function handleCopyKey() {
    if (!revealedKey) return
    try {
      await navigator.clipboard.writeText(revealedKey)
      setCopied(true)
    } catch {
      addToast({ type: 'error', title: t('account.apiKeys.reveal.copyFailed'), duration: 0 })
    }
  }

  function handleCloseReveal() {
    if (!revealAcknowledged) return
    setRevealedKey(null)
    setRevealedName('')
    setCopied(false)
    setCurlExpanded(false)
    setRevealAcknowledged(false)
  }

  const canSubmitCreate =
    name.trim().length >= 1 &&
    name.trim().length <= 100 &&
    selectedScopes.length > 0 &&
    (!hasAdminFull || (adminFullConfirmed && expiryOption !== 'never' && expiryOption !== '365')) &&
    (expiryOption !== 'custom' ||
      (customDate.length > 0 && customDate >= minCustomDate && customDate <= maxCustomDate)) &&
    !createMutation.isPending

  const curlExample = revealedKey ? buildCurlExample(revealedKey) : ''

  return (
    <SettingsSection title={t('account.apiKeys.title')} description={t('account.apiKeys.description')}>
      {!apiKeysEnabled && (
        <div
          role="status"
          className="rounded-lg border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-700 dark:bg-amber-950/30 dark:text-amber-200"
        >
          {t('account.apiKeys.disabledBanner')}
        </div>
      )}

      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('account.apiKeys.activeQuota', { active: activeCount, max: maxActiveKeys })}
        </p>
        <button
          type="button"
          onClick={openCreateModal}
          disabled={!apiKeysEnabled || activeCount >= maxActiveKeys}
          className="inline-flex items-center gap-1.5 rounded-lg bg-accent-DEFAULT px-3 py-2 text-sm font-medium text-white hover:bg-accent-600 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
        >
          <Plus className="h-4 w-4" aria-hidden="true" />
          {t('account.apiKeys.actions.create')}
        </button>
      </div>

      {isLoading && <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('common.loading')}</p>}

      {isError && <p className="text-sm text-red-600 dark:text-red-400">{t('account.apiKeys.loadError')}</p>}

      {!isLoading && !isError && keys.length === 0 && (
        <div className="rounded-lg border border-dashed border-neutral-300 dark:border-neutral-700 p-6 text-center">
          <KeyRound className="mx-auto h-6 w-6 text-neutral-400 mb-2" aria-hidden="true" />
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('account.apiKeys.empty')}</p>
        </div>
      )}

      {!isLoading && !isError && keys.length > 0 && (
        <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-700">
          <table className="w-full text-sm">
            <thead className="bg-neutral-50 dark:bg-neutral-900">
              <tr>
                <th className="px-3 py-2 text-left font-medium text-neutral-500">{t('account.apiKeys.table.name')}</th>
                <th className="px-3 py-2 text-left font-medium text-neutral-500">
                  {t('account.apiKeys.table.prefix')}
                </th>
                <th className="px-3 py-2 text-left font-medium text-neutral-500">
                  {t('account.apiKeys.table.scopes')}
                </th>
                <th className="px-3 py-2 text-left font-medium text-neutral-500">
                  {t('account.apiKeys.table.status')}
                </th>
                <th className="px-3 py-2 text-left font-medium text-neutral-500">
                  {t('account.apiKeys.table.created')}
                </th>
                <th className="px-3 py-2 text-left font-medium text-neutral-500">
                  {t('account.apiKeys.table.lastUsed')}
                </th>
                <th className="px-3 py-2 text-left font-medium text-neutral-500">
                  {t('account.apiKeys.table.expires')}
                </th>
                <th className="px-3 py-2 text-right font-medium text-neutral-500">
                  {t('account.apiKeys.table.actions')}
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800">
              {keys.map(entry => (
                <tr key={entry.id} className="hover:bg-neutral-50 dark:hover:bg-neutral-800/40">
                  <td className="px-3 py-2 font-medium text-neutral-800 dark:text-neutral-200">{entry.name}</td>
                  <td className="whitespace-nowrap px-3 py-2 font-mono text-xs text-neutral-600 dark:text-neutral-400">
                    {`${entry.key_prefix}…`}
                  </td>
                  <td className="px-3 py-2">
                    <div className="flex flex-wrap gap-1">
                      {entry.scopes.map(scope => (
                        <span
                          key={scope}
                          className="inline-flex items-center rounded bg-neutral-100 px-1.5 py-0.5 font-mono text-[11px] text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300"
                        >
                          {scope}
                        </span>
                      ))}
                    </div>
                  </td>
                  <td className="whitespace-nowrap px-3 py-2">
                    <StatusBadge status={entry.status} />
                  </td>
                  <td className="whitespace-nowrap px-3 py-2 text-xs text-neutral-600 dark:text-neutral-400">
                    {fmtDateTime(entry.created_at)}
                  </td>
                  <td className="whitespace-nowrap px-3 py-2 text-xs text-neutral-600 dark:text-neutral-400">
                    {entry.last_used_at ? (
                      <div>
                        <div>{fmtDateTime(entry.last_used_at)}</div>
                        {entry.last_used_ip && (
                          <div className="font-mono text-[11px] text-neutral-400">{entry.last_used_ip}</div>
                        )}
                      </div>
                    ) : (
                      <span>{t('account.apiKeys.never')}</span>
                    )}
                  </td>
                  <td className="whitespace-nowrap px-3 py-2 text-xs text-neutral-600 dark:text-neutral-400">
                    {entry.expires_at ? fmtDateTime(entry.expires_at) : t('account.apiKeys.neverExpires')}
                  </td>
                  <td className="whitespace-nowrap px-3 py-2 text-right">
                    {entry.status !== 'revoked' && (
                      <button
                        type="button"
                        onClick={() => setRevokeTarget(entry)}
                        className="inline-flex items-center gap-1 rounded px-2 py-1 text-xs font-medium text-red-600 hover:bg-red-50 dark:text-red-400 dark:hover:bg-red-950/40 cursor-pointer transition-colors"
                      >
                        <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                        {t('account.apiKeys.actions.revoke')}
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {/* Create API Key Modal */}
      {createOpen && (
        <ModalShell onClose={() => setCreateOpen(false)} maxWidth="max-w-2xl">
          <form onSubmit={handleCreateSubmit} className="space-y-5 max-h-[82vh] overflow-y-auto pr-1">
            <div>
              <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
                {t('account.apiKeys.create.title')}
              </h2>
              <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-1">
                {t('account.apiKeys.create.subtitle')}
              </p>
            </div>

            {/* Name */}
            <div className="space-y-1">
              <label htmlFor="api-key-name" className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('account.apiKeys.create.nameLabel')}
              </label>
              <input
                id="api-key-name"
                type="text"
                value={name}
                onChange={e => setName(e.target.value)}
                placeholder={t('account.apiKeys.create.namePlaceholder')}
                maxLength={100}
                required
                className={AUTH_INPUT_CLASS}
              />
            </div>

            {/* Quick Presets */}
            <div className="space-y-2">
              <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('account.apiKeys.create.presetsLabel')}
              </p>
              <div className="flex flex-wrap gap-2">
                {(['uploadOnly', 'readOnly', 'uploadAndHealth', 'custom'] as PresetKey[]).map(key => (
                  <button
                    key={key}
                    type="button"
                    aria-pressed={preset === key}
                    onClick={() => applyPreset(key)}
                    className={`rounded-lg border px-3 py-1.5 text-xs font-medium cursor-pointer transition-colors ${
                      preset === key
                        ? 'border-accent-DEFAULT bg-accent-DEFAULT text-white'
                        : 'border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800'
                    }`}
                  >
                    {t(`account.apiKeys.presets.${key}`)}
                  </button>
                ))}
              </div>
            </div>

            {/* Grouped User Scopes */}
            <div className="space-y-3">
              <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('account.apiKeys.create.scopesLabel')}
              </p>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                {USER_SCOPE_GROUPS.map(group => (
                  <div
                    key={group.groupKey}
                    className="rounded-lg border border-neutral-200 dark:border-neutral-700 p-3 space-y-2"
                  >
                    <p className="text-xs font-semibold uppercase tracking-wide text-neutral-500 dark:text-neutral-400">
                      {t(`account.apiKeys.scopeGroups.${group.groupKey}`)}
                    </p>
                    {group.scopes.map(scope => {
                      const checked = selectedScopes.includes(scope)
                      const scopeKey = scopeTranslationKey(scope)
                      return (
                        <label key={scope} className="flex items-start gap-2 text-xs cursor-pointer">
                          <input
                            type="checkbox"
                            checked={checked}
                            onChange={() => toggleScope(scope)}
                            className="mt-0.5 accent-accent-DEFAULT"
                          />
                          <span>
                            <span className="font-mono font-medium text-neutral-800 dark:text-neutral-200">
                              {scope}
                            </span>
                            <span className="block text-neutral-500 dark:text-neutral-400">
                              {t(`account.apiKeys.scopes.${scopeKey}`)}
                            </span>
                          </span>
                        </label>
                      )
                    })}
                  </div>
                ))}
              </div>
            </div>

            {/* Admin Scopes (admins only) */}
            {isAdmin && (
              <div className="rounded-lg border border-amber-300 dark:border-amber-700/70 bg-amber-50/40 dark:bg-amber-950/20 p-3 space-y-2">
                <p className="text-xs font-semibold uppercase tracking-wide text-amber-700 dark:text-amber-400">
                  {t('account.apiKeys.scopeGroups.admin')}
                </p>
                {ADMIN_SCOPES.map(scope => {
                  const checked = selectedScopes.includes(scope)
                  const scopeKey = scopeTranslationKey(scope)
                  return (
                    <label key={scope} className="flex items-start gap-2 text-xs cursor-pointer">
                      <input
                        type="checkbox"
                        checked={checked}
                        onChange={() => toggleScope(scope)}
                        className="mt-0.5 accent-red-600"
                      />
                      <span>
                        <span className="font-mono font-medium text-neutral-800 dark:text-neutral-200">{scope}</span>
                        <span className="block text-neutral-600 dark:text-neutral-400">
                          {t(`account.apiKeys.scopes.${scopeKey}`)}
                        </span>
                      </span>
                    </label>
                  )
                })}

                {hasAdminFull && (
                  <div className="mt-2 rounded-lg border border-red-300 bg-red-50 p-3 text-xs text-red-800 dark:border-red-700 dark:bg-red-950/40 dark:text-red-200 space-y-2">
                    <div className="flex items-start gap-2">
                      <AlertTriangle
                        className="h-4 w-4 shrink-0 mt-0.5 text-red-600 dark:text-red-400"
                        aria-hidden="true"
                      />
                      <p>{t('account.apiKeys.adminFullWarning')}</p>
                    </div>
                    <label className="flex items-start gap-2 cursor-pointer font-medium">
                      <input
                        type="checkbox"
                        checked={adminFullConfirmed}
                        onChange={e => setAdminFullConfirmed(e.target.checked)}
                        className="mt-0.5 accent-red-600"
                      />
                      <span>{t('account.apiKeys.adminFullConfirm')}</span>
                    </label>
                  </div>
                )}
              </div>
            )}

            {/* Expiry Selector */}
            <div className="space-y-2">
              <label htmlFor="api-key-expiry" className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('account.apiKeys.create.expiryLabel')}
              </label>
              <select
                id="api-key-expiry"
                value={expiryOption}
                onChange={e => setExpiryOption(e.target.value as ExpiryOption)}
                className={AUTH_INPUT_CLASS}
              >
                <option value="30">{t('account.apiKeys.expiry.days30')}</option>
                <option value="90">{t('account.apiKeys.expiry.days90')}</option>
                {!hasAdminFull && <option value="365">{t('account.apiKeys.expiry.days365')}</option>}
                <option value="custom">{t('account.apiKeys.expiry.custom')}</option>
                {!hasAdminFull && <option value="never">{t('account.apiKeys.expiry.never')}</option>}
              </select>

              {expiryOption === 'custom' && (
                <input
                  type="date"
                  value={customDate}
                  min={minCustomDate}
                  max={maxCustomDate}
                  onChange={e => setCustomDate(e.target.value)}
                  aria-label={t('account.apiKeys.expiry.customDateLabel')}
                  required
                  className={AUTH_INPUT_CLASS}
                />
              )}
              {hasAdminFull && (
                <p className="text-xs text-neutral-500 dark:text-neutral-400">
                  {t('account.apiKeys.expiry.adminFullCapHint')}
                </p>
              )}
            </div>

            <div className="flex justify-end gap-2 pt-2 border-t border-neutral-100 dark:border-neutral-800">
              <button
                type="button"
                onClick={() => setCreateOpen(false)}
                disabled={createMutation.isPending}
                className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-600 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-400 dark:hover:bg-neutral-800 disabled:opacity-50"
              >
                {t('common.cancel')}
              </button>
              <button
                type="submit"
                disabled={!canSubmitCreate}
                className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {createMutation.isPending ? t('account.apiKeys.create.creating') : t('account.apiKeys.create.submit')}
              </button>
            </div>
          </form>
        </ModalShell>
      )}

      {/* One-Time Reveal Modal */}
      {revealedKey && (
        <ModalShell onClose={revealAcknowledged ? handleCloseReveal : () => {}} maxWidth="max-w-xl">
          <div className="space-y-4">
            <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('account.apiKeys.reveal.title', { name: revealedName })}
            </h2>
            <p className="text-sm text-amber-700 dark:text-amber-300 rounded-lg border border-amber-300 bg-amber-50 px-3 py-2 dark:border-amber-700 dark:bg-amber-950/40">
              {t('account.apiKeys.reveal.oneTimeNotice')}
            </p>

            <div className="flex items-center gap-2 rounded-lg border border-neutral-300 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-900 p-3">
              <code
                data-testid="revealed-api-key"
                className="flex-1 break-all font-mono text-xs text-neutral-900 dark:text-neutral-100 select-all"
              >
                {revealedKey}
              </code>
              <button
                type="button"
                onClick={() => {
                  void handleCopyKey()
                }}
                className="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-xs font-medium text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
              >
                {copied ? (
                  <Check className="h-3.5 w-3.5 text-green-600" aria-hidden="true" />
                ) : (
                  <Copy className="h-3.5 w-3.5" aria-hidden="true" />
                )}
                {copied ? t('account.apiKeys.reveal.copied') : t('account.apiKeys.reveal.copy')}
              </button>
            </div>

            {/* Collapsible curl upload example */}
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-700">
              <button
                type="button"
                onClick={() => setCurlExpanded(v => !v)}
                className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800/40 cursor-pointer"
              >
                {curlExpanded ? (
                  <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
                ) : (
                  <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
                )}
                {t('account.apiKeys.reveal.curlExampleToggle')}
              </button>
              {curlExpanded && (
                <pre className="overflow-x-auto border-t border-neutral-200 dark:border-neutral-700 bg-neutral-950 p-3 text-[11px] text-neutral-100 font-mono">
                  {curlExample}
                </pre>
              )}
            </div>

            <label className="flex items-start gap-2 text-xs text-neutral-700 dark:text-neutral-300 cursor-pointer">
              <input
                type="checkbox"
                checked={revealAcknowledged}
                onChange={e => setRevealAcknowledged(e.target.checked)}
                className="mt-0.5 accent-accent-DEFAULT"
              />
              <span>{t('account.apiKeys.reveal.acknowledgeLabel')}</span>
            </label>

            <div className="flex justify-end">
              <button
                type="button"
                onClick={handleCloseReveal}
                disabled={!revealAcknowledged}
                className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {t('common.close')}
              </button>
            </div>
          </div>
        </ModalShell>
      )}

      {/* Revoke Confirmation Modal */}
      {revokeTarget && (
        <ConfirmModal
          title={t('account.apiKeys.revokeConfirm.title')}
          message={t('account.apiKeys.revokeConfirm.message', {
            name: revokeTarget.name,
            prefix: revokeTarget.key_prefix,
          })}
          confirmLabel={t('account.apiKeys.actions.revoke')}
          isPending={revokeMutation.isPending}
          onConfirm={() => revokeMutation.mutate(revokeTarget.id)}
          onClose={() => setRevokeTarget(null)}
        />
      )}
    </SettingsSection>
  )
}
