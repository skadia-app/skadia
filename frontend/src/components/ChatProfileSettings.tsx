import { useId, useState } from 'react'
import { ChevronDown } from 'lucide-react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { apiFetch } from '@/lib/auth'
import { useToast } from '@/lib/toast'
import Toggle from '@/components/Toggle'

// -----------------------------------------------------------------------
// Types
// -----------------------------------------------------------------------

interface ChatProfile {
  // Tools & Routing
  max_tools: number
  tool_exposure: ToolExposure
  max_tools_per_turn: number
  tool_result_limit: number
  max_hops: number

  // Schema & SQL
  enable_sql_agent: boolean

  // Prompt & Context
  few_shot_count: number
  system_prompt_mode: 'compact' | 'standard' | 'rich'
  max_context_tokens: number
  history_messages: number

  temperature: number
  top_p?: number
  presence_penalty: number
  max_response_tokens: number
  replay_turns?: number
}

type ToolExposure = 'auto' | 'full' | 'index' | 'domains'
type ConcreteProfilePreset = 'tiny' | 'small' | 'medium' | 'large'
type ProfilePreset = 'auto' | ConcreteProfilePreset | 'custom'
type BackendDefaultProfile = 'auto' | ConcreteProfilePreset
type CapabilityChoice = '' | ConcreteProfilePreset
type ResolvedFrom = 'context_window' | 'model_name' | 'user_override'

interface ChatUserSetting {
  enabled: boolean
  model?: string
  base_profile: ProfilePreset
  capability_profile: CapabilityChoice
  overrides: Partial<ChatProfile>
}

interface ChatProfileDefaults {
  default_profile: BackendDefaultProfile
  auto_resolved_profile?: ConcreteProfilePreset
  auto_budget_profile?: ConcreteProfilePreset
  budget_profile?: ConcreteProfilePreset
  budget_resolved_from?: ResolvedFrom
  capability_profile?: ConcreteProfilePreset
  capability_resolved_from?: ResolvedFrom
  active_context_window?: number
  presets: Record<ConcreteProfilePreset, ChatProfile>
}

const DEFAULT_SETTING: ChatUserSetting = {
  enabled: true,
  base_profile: 'auto',
  capability_profile: '',
  overrides: {},
}

const CONCRETE_PRESETS: ConcreteProfilePreset[] = ['tiny', 'small', 'medium', 'large']
const TOOL_EXPOSURES: ToolExposure[] = ['auto', 'full', 'index', 'domains']
const MAX_HOPS_MIN = 2
const MAX_HOPS_MAX = 16
const MAX_HOPS_FALLBACK = 6
// A context cap below this share of the model window triggers a hint.
const CONTEXT_CAP_WARN_RATIO = 0.5

// Fields that follow the budget preset (derived from the context window); everything else follows
// the model class.
const BUDGET_FIELDS = [
  'max_tools',
  'history_messages',
  'tool_result_limit',
  'max_response_tokens',
  'max_context_tokens',
  'replay_turns',
] as const satisfies readonly (keyof ChatProfile)[]

const CONTEXT_WINDOW_MIN = 1024
const CONTEXT_WINDOW_MAX = 2000000

interface ProfileAxes {
  budget: ConcreteProfilePreset
  budgetFrom: ResolvedFrom
  capability: ConcreteProfilePreset
  capabilityFrom: ResolvedFrom
}

// Mirrors the backend's two-axis resolution so unsaved changes can be previewed.
function resolveAxes(setting: ChatUserSetting, defaults: ChatProfileDefaults): ProfileAxes {
  if (setting.base_profile !== 'auto' && setting.base_profile !== 'custom') {
    return {
      budget: setting.base_profile,
      budgetFrom: 'user_override',
      capability: setting.base_profile,
      capabilityFrom: 'user_override',
    }
  }
  const budget = defaults.auto_budget_profile ?? defaults.auto_resolved_profile ?? 'small'
  const budgetFrom: ResolvedFrom =
    defaults.budget_resolved_from && defaults.budget_resolved_from !== 'user_override'
      ? defaults.budget_resolved_from
      : defaults.active_context_window
        ? 'context_window'
        : 'model_name'
  if (setting.capability_profile) {
    return { budget, budgetFrom, capability: setting.capability_profile, capabilityFrom: 'user_override' }
  }
  return {
    budget,
    budgetFrom,
    capability: defaults.auto_resolved_profile ?? budget,
    capabilityFrom: 'model_name',
  }
}

function resolveProfile(setting: ChatUserSetting, defaults: ChatProfileDefaults): ChatProfile {
  const axes = resolveAxes(setting, defaults)
  const classPreset = defaults.presets[axes.capability] ?? defaults.presets.small
  const budgetPreset = defaults.presets[axes.budget] ?? defaults.presets.small
  const merged: Record<string, unknown> = { ...classPreset }
  for (const field of BUDGET_FIELDS) {
    if (field in budgetPreset) merged[field] = budgetPreset[field]
    else delete merged[field]
  }
  return { ...merged, ...setting.overrides } as unknown as ChatProfile
}

// Older saved settings carry use_router instead of tool_exposure.
function normalizeOverrides(raw: unknown): Partial<ChatProfile> {
  if (!raw || typeof raw !== 'object') return {}
  const { use_router: legacyRouter, ...rest } = raw as Partial<ChatProfile> & { use_router?: boolean }
  if (typeof legacyRouter === 'boolean' && rest.tool_exposure === undefined) {
    rest.tool_exposure = legacyRouter ? 'auto' : 'full'
  }
  return rest
}

interface ProfileTranslator {
  (key: string): string
  (key: string, options: Record<string, unknown>): string
}

function validateChatProfileSetting(setting: ChatUserSetting, t: ProfileTranslator): string | null {
  const hops = setting.overrides.max_hops
  if (hops !== undefined && (!Number.isInteger(hops) || hops < MAX_HOPS_MIN || hops > MAX_HOPS_MAX)) {
    return t('components.chatProfile.validation.maxHops', { min: MAX_HOPS_MIN, max: MAX_HOPS_MAX })
  }
  const value = setting.overrides.max_context_tokens
  if (value === undefined) return null
  if (!Number.isInteger(value) || value < CONTEXT_WINDOW_MIN || value > CONTEXT_WINDOW_MAX) {
    return t('components.chatProfile.validation.contextTokens', { min: CONTEXT_WINDOW_MIN, max: CONTEXT_WINDOW_MAX })
  }
  return null
}

async function fetchJSON<T>(path: string): Promise<T> {
  const res = await apiFetch(path)
  if (!res.ok) {
    throw new Error(`request failed with status ${res.status}`)
  }
  return res.json() as Promise<T>
}

function describeOrigin(from: ResolvedFrom, contextWindow: number | undefined, t: ProfileTranslator): string {
  if (from === 'context_window') {
    return contextWindow !== undefined
      ? t('components.chatProfile.origin.contextWindow', { tokens: contextWindow })
      : t('components.chatProfile.origin.contextWindowUnknown')
  }
  if (from === 'model_name') return t('components.chatProfile.origin.modelName')
  return t('components.chatProfile.origin.userOverride')
}

async function saveChatProfile(value: ChatUserSetting): Promise<void> {
  const res = await apiFetch('/api/v1/settings/ml/user/chat_profile', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(value),
  })
  if (!res.ok) {
    throw new Error(`request failed with status ${res.status}`)
  }
}

// -----------------------------------------------------------------------
// Sub-components
// -----------------------------------------------------------------------

function SliderRow({
  label,
  value,
  min,
  max,
  step = 1,
  format,
  hint,
  onChange,
  disabled,
}: {
  label: string
  value: number
  min: number
  max: number
  step?: number
  format?: (v: number) => string
  hint?: string
  onChange: (v: number) => void
  disabled: boolean
}) {
  const id = useId()
  const display = format ? format(value) : String(value)
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between">
        <label htmlFor={id} className="text-sm text-neutral-700 dark:text-neutral-300">
          {label}
        </label>
        <span className="text-sm font-mono text-neutral-500 dark:text-neutral-400 w-12 text-right">{display}</span>
      </div>
      <input
        id={id}
        type="range"
        min={min}
        max={max}
        step={step}
        value={value}
        disabled={disabled}
        onChange={e => onChange(Number(e.target.value))}
        className="w-full h-1.5 rounded-full appearance-none cursor-pointer disabled:cursor-not-allowed disabled:opacity-40 [--track-color:#d4d4d4] dark:[--track-color:#525252]"
        style={{
          accentColor: 'var(--color-accent-DEFAULT, #f97316)',
          background: disabled
            ? 'var(--track-color)'
            : `linear-gradient(to right, var(--color-accent-DEFAULT, #f97316) 0%, var(--color-accent-DEFAULT, #f97316) ${((value - min) / (max - min)) * 100}%, var(--track-color) ${((value - min) / (max - min)) * 100}%, var(--track-color) 100%)`,
        }}
      />
      {hint && <p className="text-xs text-neutral-500 dark:text-neutral-400">{hint}</p>}
    </div>
  )
}

function SelectRow<T extends string>({
  label,
  value,
  options,
  onChange,
  disabled,
}: {
  label: string
  value: T
  options: { value: T; label: string }[]
  onChange: (v: T) => void
  disabled: boolean
}) {
  const id = useId()
  return (
    <div className="flex items-center justify-between gap-4">
      <label htmlFor={id} className="text-sm text-neutral-700 dark:text-neutral-300 flex-1">
        {label}
      </label>
      <select
        id={id}
        value={value}
        disabled={disabled}
        onChange={e => onChange(e.target.value as T)}
        className="text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1 disabled:opacity-40 disabled:cursor-not-allowed"
      >
        {options.map(o => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </select>
    </div>
  )
}

function OptionalNumberRow({
  label,
  value,
  placeholder,
  hint,
  min,
  max,
  step = 1,
  onChange,
  disabled,
}: {
  label: string
  value: number | undefined
  placeholder?: string
  hint?: string
  min: number
  max: number
  step?: number
  onChange: (v: number | undefined) => void
  disabled: boolean
}) {
  const id = useId()
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between gap-4">
        <label htmlFor={id} className="text-sm text-neutral-700 dark:text-neutral-300 flex-1">
          {label}
        </label>
        <input
          id={id}
          type="number"
          min={min}
          max={max}
          step={step}
          value={value ?? ''}
          placeholder={placeholder}
          disabled={disabled}
          onChange={e => {
            const raw = e.target.value.trim()
            if (raw === '') {
              onChange(undefined)
              return
            }
            const next = Number(raw)
            if (Number.isFinite(next)) onChange(next)
          }}
          className="w-44 text-sm font-mono rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1 disabled:opacity-40 disabled:cursor-not-allowed"
        />
      </div>
      {hint && <p className="text-xs text-neutral-500 dark:text-neutral-400">{hint}</p>}
    </div>
  )
}

function ToggleRow({
  label,
  description,
  value,
  onChange,
  disabled,
}: {
  label: string
  description?: string
  value: boolean
  onChange: (v: boolean) => void
  disabled: boolean
}) {
  return (
    <div className="flex items-center justify-between gap-4 py-0.5">
      <div className="min-w-0 flex-1">
        <span className="text-sm text-neutral-700 dark:text-neutral-300">{label}</span>
        {description && <span className="text-xs text-neutral-500 dark:text-neutral-400 ml-2">— {description}</span>}
      </div>
      <Toggle checked={value} onChange={onChange} disabled={disabled} aria-label={label} />
    </div>
  )
}

interface CollapsibleSectionProps {
  title: string
  children: React.ReactNode
  defaultOpen?: boolean
}

function CollapsibleSection({ title, children, defaultOpen = false }: CollapsibleSectionProps) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <div className="border border-neutral-100 dark:border-neutral-800/60 rounded-lg overflow-hidden">
      <button
        type="button"
        onClick={() => setOpen(v => !v)}
        className="w-full flex items-center justify-between px-4 py-3 text-sm font-medium text-neutral-800 dark:text-neutral-200 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 cursor-pointer transition-colors"
      >
        <span>{title}</span>
        <ChevronDown
          className={`h-4 w-4 text-neutral-400 transition-transform duration-200 ${open ? 'rotate-180' : ''}`}
        />
      </button>
      {open && (
        <div className="px-4 pb-4 pt-2 space-y-3 border-t border-neutral-100 dark:border-neutral-800/60">
          {children}
        </div>
      )}
    </div>
  )
}

// -----------------------------------------------------------------------
// Main component
// -----------------------------------------------------------------------

export default function ChatProfileSettings() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()

  const {
    data: allUserSettings,
    isLoading: settingsLoading,
    isError: settingsError,
  } = useQuery({
    queryKey: ['ml-user-settings', 'chat-profile'],
    queryFn: () => fetchJSON<Record<string, unknown>>('/api/v1/settings/ml/user'),
  })

  const {
    data: profileDefaults,
    isLoading: defaultsLoading,
    isError: defaultsError,
  } = useQuery({
    queryKey: ['ml-user-settings', 'chat-profile-defaults'],
    queryFn: () => fetchJSON<ChatProfileDefaults>('/api/v1/settings/ml/chat-profile-defaults'),
  })

  // Extract and defensively normalize chat_profile from the flat user settings map
  const fallbackSetting: ChatUserSetting = {
    ...DEFAULT_SETTING,
    base_profile: profileDefaults?.default_profile ?? DEFAULT_SETTING.base_profile,
  }
  const profileSelectId = useId()
  const capabilitySelectId = useId()
  const rawSaved = allUserSettings?.['chat_profile'] as Partial<ChatUserSetting> | undefined
  const savedSetting: ChatUserSetting = rawSaved
    ? {
        enabled: typeof rawSaved.enabled === 'boolean' ? rawSaved.enabled : fallbackSetting.enabled,
        model: rawSaved.model,
        base_profile: rawSaved.base_profile || fallbackSetting.base_profile,
        capability_profile:
          rawSaved.capability_profile && CONCRETE_PRESETS.includes(rawSaved.capability_profile)
            ? rawSaved.capability_profile
            : '',
        overrides: normalizeOverrides(rawSaved.overrides),
      }
    : fallbackSetting

  const [local, setLocal] = useState<ChatUserSetting | null>(null)
  const setting = local ?? savedSetting

  const isCustom = setting.base_profile === 'custom'
  const profile = profileDefaults ? resolveProfile(setting, profileDefaults) : null
  const axes = profileDefaults ? resolveAxes(setting, profileDefaults) : null
  const capabilityEditable = setting.base_profile === 'auto' || isCustom

  function patchSetting(patch: Partial<ChatUserSetting>) {
    setLocal(prev => ({ ...(prev ?? savedSetting), ...patch }))
  }

  function patchProfile(patch: Partial<ChatProfile>) {
    setLocal(prev => {
      const current = prev ?? savedSetting
      const nextOverrides: Partial<ChatProfile> = { ...current.overrides, ...patch }
      if ('max_context_tokens' in patch && patch.max_context_tokens === undefined) {
        delete nextOverrides.max_context_tokens
      }
      return {
        ...current,
        overrides: nextOverrides,
      }
    })
  }

  function handlePresetChange(preset: ProfilePreset) {
    if (!profile) return
    if (preset === 'custom') {
      // Switch to custom — copy current preset values except max_context_tokens so
      // no unintended context cap is created unless explicitly entered by the user.
      // replay_turns is budget-derived and not user-tunable, so it is not frozen either.
      const { max_context_tokens: _unused, replay_turns: _replay, ...customOverrides } = profile
      void _unused
      void _replay
      patchSetting({ base_profile: 'custom', overrides: customOverrides })
    } else {
      // Switch to preset — clear overrides; an explicit preset covers both axes
      patchSetting({
        base_profile: preset,
        overrides: {},
        capability_profile: preset === 'auto' ? setting.capability_profile : '',
      })
    }
  }

  function handleResetToPreset() {
    if (setting.base_profile !== 'custom') {
      patchSetting({ overrides: {} })
    }
  }

  const saveMutation = useMutation({
    mutationFn: saveChatProfile,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['ml-user-settings'] })
      setLocal(null)
      addToast({ type: 'success', title: t('components.chatProfile.toasts.saved') })
    },
    onError: () => {
      addToast({ type: 'error', title: t('components.chatProfile.toasts.saveFailed'), duration: 0 })
    },
  })

  const isDirty = local !== null

  const handleSave = () => {
    const validationError = validateChatProfileSetting(setting, t)
    if (validationError) {
      addToast({ type: 'error', title: validationError, duration: 0 })
      return
    }
    saveMutation.mutate(setting)
  }

  if (defaultsLoading || settingsLoading) {
    return (
      <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
        <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
          {t('components.chatProfile.title')}
        </h2>
        <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('components.chatProfile.loading')}</p>
      </section>
    )
  }

  if (settingsError) {
    return (
      <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
        <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
          {t('components.chatProfile.title')}
        </h2>
        <p className="text-sm text-red-600 dark:text-red-400 mt-1">{t('components.chatProfile.loadError')}</p>
      </section>
    )
  }

  if (defaultsError || !profileDefaults || !profile || !axes) {
    return (
      <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
        <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
          {t('components.chatProfile.title')}
        </h2>
        <p className="text-sm text-red-600 dark:text-red-400 mt-1">{t('components.chatProfile.defaultsError')}</p>
      </section>
    )
  }

  return (
    <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-5">
      {/* Header */}
      <div className="flex items-start gap-4">
        <div>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
            {t('components.chatProfile.title')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
            {t('components.chatProfile.description')}
          </p>
        </div>
      </div>

      {/* Grundeinstellungen */}
      <div className="space-y-3">
        <p className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
          {t('components.chatProfile.sections.basic')}
        </p>

        <ToggleRow
          label={t('components.chatProfile.enabled.label')}
          description={t('components.chatProfile.enabled.description')}
          value={setting.enabled}
          onChange={v => patchSetting({ enabled: v })}
          disabled={false}
        />

        <div className="flex items-center justify-between gap-4">
          <label htmlFor={profileSelectId} className="text-sm text-neutral-700 dark:text-neutral-300 flex-1">
            {t('components.chatProfile.profile.label')}
          </label>
          <div className="flex items-center gap-2">
            <select
              id={profileSelectId}
              value={setting.base_profile}
              onChange={e => handlePresetChange(e.target.value as ProfilePreset)}
              className="text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1"
            >
              <option value="auto">
                {profileDefaults.auto_resolved_profile
                  ? t('components.chatProfile.profile.options.autoResolved', {
                      preset: t(`components.chatProfile.profile.options.${profileDefaults.auto_resolved_profile}`),
                    })
                  : t('components.chatProfile.profile.options.auto')}
              </option>
              <option value="tiny">{t('components.chatProfile.profile.options.tiny')}</option>
              <option value="small">{t('components.chatProfile.profile.options.small')}</option>
              <option value="medium">{t('components.chatProfile.profile.options.medium')}</option>
              <option value="large">{t('components.chatProfile.profile.options.large')}</option>
              <option value="custom">{t('components.chatProfile.profile.options.custom')}</option>
            </select>
            {!isCustom && (setting.base_profile === 'auto' || setting.base_profile in profileDefaults.presets) && (
              <button
                type="button"
                onClick={handleResetToPreset}
                className="cursor-pointer text-xs text-neutral-400 dark:text-neutral-500 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
                title={t('components.chatProfile.profile.resetTitle')}
              >
                ↺
              </button>
            )}
          </div>
        </div>

        <div className="flex items-center justify-between gap-4">
          <label htmlFor={capabilitySelectId} className="text-sm text-neutral-700 dark:text-neutral-300 flex-1">
            {t('components.chatProfile.capability.label')}
          </label>
          <select
            id={capabilitySelectId}
            value={capabilityEditable ? setting.capability_profile : ''}
            disabled={!capabilityEditable}
            onChange={e => patchSetting({ capability_profile: e.target.value as CapabilityChoice })}
            className="text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-2 py-1 disabled:opacity-40 disabled:cursor-not-allowed"
          >
            <option value="">
              {profileDefaults.auto_resolved_profile
                ? t('components.chatProfile.profile.options.autoResolved', {
                    preset: t(`components.chatProfile.profile.options.${profileDefaults.auto_resolved_profile}`),
                  })
                : t('components.chatProfile.profile.options.auto')}
            </option>
            {CONCRETE_PRESETS.map(preset => (
              <option key={preset} value={preset}>
                {t(`components.chatProfile.profile.options.${preset}`)}
              </option>
            ))}
          </select>
        </div>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {capabilityEditable
            ? t('components.chatProfile.capability.hint')
            : t('components.chatProfile.capability.disabledHint')}
        </p>

        <div className="rounded-lg bg-neutral-50 dark:bg-neutral-800/50 px-3 py-2 space-y-1">
          <p className="text-sm text-neutral-700 dark:text-neutral-300">
            {t('components.chatProfile.axes.budget', {
              profile: axes.budget,
              origin: describeOrigin(axes.budgetFrom, profileDefaults.active_context_window, t),
            })}
          </p>
          <p className="text-sm text-neutral-700 dark:text-neutral-300">
            {t('components.chatProfile.axes.capability', {
              profile: axes.capability,
              origin: describeOrigin(axes.capabilityFrom, undefined, t),
            })}
          </p>
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('components.chatProfile.axes.hint')}</p>
        </div>

        {!isCustom && (
          <p className="text-xs text-neutral-400 dark:text-neutral-500 italic">
            {t('components.chatProfile.profile.hint')}
          </p>
        )}
      </div>

      {/* Tools & Routing */}
      <CollapsibleSection title={t('components.chatProfile.sections.tools')}>
        <SelectRow
          label={t('components.chatProfile.toolExposure.label')}
          value={profile.tool_exposure ?? 'auto'}
          options={TOOL_EXPOSURES.map(mode => ({
            value: mode,
            label: t(`components.chatProfile.toolExposure.options.${mode}.label`),
          }))}
          onChange={v => patchProfile({ tool_exposure: v })}
          disabled={!isCustom}
        />
        <ul className="text-xs text-neutral-500 dark:text-neutral-400 space-y-0.5 list-disc pl-4">
          {TOOL_EXPOSURES.map(mode => (
            <li key={mode}>
              <span className="font-medium">{t(`components.chatProfile.toolExposure.options.${mode}.label`)}:</span>{' '}
              {t(`components.chatProfile.toolExposure.options.${mode}.description`)}
            </li>
          ))}
        </ul>
        <SliderRow
          label={t('components.chatProfile.maxTools')}
          value={profile.max_tools}
          min={1}
          max={30}
          hint={t('components.chatProfile.maxToolsHint')}
          onChange={v => patchProfile({ max_tools: v })}
          disabled={!isCustom}
        />
        <SliderRow
          label={t('components.chatProfile.maxHops')}
          value={profile.max_hops ?? MAX_HOPS_FALLBACK}
          min={MAX_HOPS_MIN}
          max={MAX_HOPS_MAX}
          hint={t('components.chatProfile.maxHopsHint')}
          onChange={v => patchProfile({ max_hops: v })}
          disabled={!isCustom}
        />
        <SliderRow
          label={t('components.chatProfile.maxToolsPerTurn')}
          value={profile.max_tools_per_turn}
          min={1}
          max={5}
          onChange={v => patchProfile({ max_tools_per_turn: v })}
          disabled={!isCustom}
        />
        <SliderRow
          label={t('components.chatProfile.toolResultLimit')}
          value={profile.tool_result_limit}
          min={3}
          max={50}
          onChange={v => patchProfile({ tool_result_limit: v })}
          disabled={!isCustom}
        />
      </CollapsibleSection>

      {/* Schema & SQL */}
      <CollapsibleSection title={t('components.chatProfile.sections.schema')}>
        <ToggleRow
          label={t('components.chatProfile.sqlAgent.label')}
          description={t('components.chatProfile.sqlAgent.description')}
          value={profile.enable_sql_agent}
          onChange={v => patchProfile({ enable_sql_agent: v })}
          disabled={!isCustom}
        />
      </CollapsibleSection>

      {/* Prompt & Kontext */}
      <CollapsibleSection title={t('components.chatProfile.sections.prompt')}>
        <SliderRow
          label={t('components.chatProfile.fewShotCount')}
          value={profile.few_shot_count}
          min={0}
          max={5}
          onChange={v => patchProfile({ few_shot_count: v })}
          disabled={!isCustom}
        />
        <SelectRow
          label={t('components.chatProfile.systemPromptMode.label')}
          value={profile.system_prompt_mode}
          options={[
            { value: 'compact', label: t('components.chatProfile.systemPromptMode.options.compact') },
            { value: 'standard', label: t('components.chatProfile.systemPromptMode.options.standard') },
            { value: 'rich', label: t('components.chatProfile.systemPromptMode.options.rich') },
          ]}
          onChange={v => patchProfile({ system_prompt_mode: v })}
          disabled={!isCustom}
        />
        <OptionalNumberRow
          label={t('components.chatProfile.maxContextTokens')}
          value={
            isCustom
              ? setting.overrides.max_context_tokens
              : (profileDefaults.active_context_window ?? profile.max_context_tokens)
          }
          placeholder={
            profileDefaults.active_context_window
              ? t('components.chatProfile.maxContextTokensPlaceholder', {
                  tokens: profileDefaults.active_context_window,
                })
              : t('components.chatProfile.maxContextTokensPlaceholderDefault')
          }
          hint={t('components.chatProfile.maxContextTokensHint')}
          min={CONTEXT_WINDOW_MIN}
          max={CONTEXT_WINDOW_MAX}
          step={1024}
          onChange={v => patchProfile({ max_context_tokens: v })}
          disabled={!isCustom}
        />
        {isCustom &&
          profileDefaults.active_context_window !== undefined &&
          setting.overrides.max_context_tokens !== undefined &&
          setting.overrides.max_context_tokens < profileDefaults.active_context_window * CONTEXT_CAP_WARN_RATIO && (
            <p
              role="note"
              className="text-xs text-amber-700 dark:text-amber-300 bg-amber-50 dark:bg-amber-950/30 border border-amber-200 dark:border-amber-900/50 rounded-lg px-3 py-2"
            >
              {t('components.chatProfile.contextCapWarning', {
                cap: setting.overrides.max_context_tokens,
                window: profileDefaults.active_context_window,
              })}
            </p>
          )}
        <SliderRow
          label={t('components.chatProfile.historyMessages')}
          value={profile.history_messages}
          min={5}
          max={30}
          onChange={v => patchProfile({ history_messages: v })}
          disabled={!isCustom}
        />
      </CollapsibleSection>

      <CollapsibleSection title={t('components.chatProfile.sections.response')}>
        <SliderRow
          label={t('components.chatProfile.maxResponseTokens')}
          value={profile.max_response_tokens}
          min={500}
          max={16000}
          step={500}
          onChange={v => patchProfile({ max_response_tokens: v })}
          disabled={!isCustom}
        />
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('components.chatProfile.responseHint')}</p>
      </CollapsibleSection>

      {isCustom && (
        <p className="text-xs text-neutral-400 dark:text-neutral-500 pt-1 border-t border-neutral-100 dark:border-neutral-800/60">
          {t('components.chatProfile.customHint')}
        </p>
      )}
      <div className="flex justify-end gap-3">
        {isDirty && (
          <button
            type="button"
            onClick={() => setLocal(null)}
            className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 underline cursor-pointer transition-colors"
          >
            {t('common.cancel')}
          </button>
        )}
        <button
          type="button"
          onClick={handleSave}
          disabled={!isDirty || saveMutation.isPending}
          className="px-4 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
        >
          {saveMutation.isPending ? t('common.saving') : t('common.save')}
        </button>
      </div>
    </section>
  )
}
