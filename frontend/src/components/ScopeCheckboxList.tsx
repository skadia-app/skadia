import { useState, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { i18n } from '@/i18n/i18n'
import type { Capabilities } from '@/api/routes'
import { REPROCESS_SCOPE_KEYS, GEO_SCOPE_KEYS, scopeAvailable, type AnyReprocessKey } from '@/lib/reprocessScopes'
import { ANALYSIS_MODULES, scopeRequiresML, type EnrichmentModuleName } from '@/lib/enrichmentModuleCatalog'
import { formatList } from '@/lib/format'
import type { Toast } from '@/lib/toast'
import { cn } from '@/lib/utils'

interface CheckboxItemProps {
  label: string
  description?: string
  checked: boolean
  onChange: () => void
  isInline: boolean
  badge?: ReactNode
  /** Shown with its state but not toggleable. */
  disabled?: boolean
  /** Id of a visible explanation of the checkbox. */
  describedBy?: string
}

function CheckboxItem({
  label,
  description,
  checked,
  onChange,
  isInline,
  badge,
  disabled = false,
  describedBy,
}: CheckboxItemProps) {
  const [visible, setVisible] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)

  const handleEnter = () => {
    if (!description) return
    timer.current = setTimeout(() => setVisible(true), 1000)
  }

  const handleLeave = () => {
    if (timer.current) {
      clearTimeout(timer.current)
      timer.current = null
    }
    setVisible(false)
  }

  return (
    <label
      className={cn(
        isInline ? 'relative flex items-center gap-1.5' : 'relative flex items-center gap-3 group select-none',
        disabled ? 'cursor-not-allowed opacity-50' : 'cursor-pointer',
      )}
      onMouseEnter={handleEnter}
      onMouseLeave={handleLeave}
    >
      <input
        type="checkbox"
        checked={checked}
        onChange={() => {
          if (!disabled) onChange()
        }}
        disabled={disabled}
        aria-disabled={disabled || undefined}
        aria-describedby={describedBy}
        className={cn('accent-accent-DEFAULT', isInline && 'rounded', 'disabled:cursor-not-allowed')}
      />
      <span
        className={
          isInline
            ? 'text-sm text-neutral-700 dark:text-neutral-300'
            : 'text-sm text-neutral-600 dark:text-neutral-400 group-hover:text-neutral-900 dark:group-hover:text-neutral-100'
        }
      >
        {label}
        {badge}
      </span>
      {description && visible && (
        <div
          className="absolute left-0 top-full mt-1 z-50 px-2.5 py-1.5 rounded-md
                        bg-neutral-800 dark:bg-neutral-700 text-white text-xs
                        shadow-lg pointer-events-none w-max max-w-64 leading-snug"
        >
          {description}
        </div>
      )}
    </label>
  )
}

interface Props {
  selected: Set<AnyReprocessKey>
  onToggle: (key: AnyReprocessKey) => void
  layout?: 'vertical' | 'inline'
  capabilities?: Capabilities | null
  /** Workshop-only scopes (`lib/reprocessScopes` `WORKSHOP_SCOPE_KEYS`), listed after the geo group. */
  workshopScopes?: readonly string[]
  /** Scopes shown with their state but not toggleable. */
  disabledKeys?: ReadonlySet<string>
  /** Extra content under a workshop scope's explanation (a link to its results, for example). */
  workshopScopeFooter?: (key: string) => ReactNode
}

const NO_DISABLED_KEYS: ReadonlySet<string> = new Set()

const ANALYSIS_MODULE_BY_SCOPE = new Map<string, EnrichmentModuleName>(
  ANALYSIS_MODULES.flatMap(module =>
    module.reprocess.type === 'standalone' || module.reprocess.type === 'coveredBy'
      ? [[module.reprocess.scope, module.name] as const]
      : [],
  ),
)

export function analysisModuleNameForScope(key: string): EnrichmentModuleName | 'unknown' {
  return ANALYSIS_MODULE_BY_SCOPE.get(key) ?? 'unknown'
}

export function analysisModuleLabelKeyForScope(key: string): string {
  return `settingsPage.analysis.modules.${analysisModuleNameForScope(key)}.label`
}

/** i18n key of a scope's label: its own text, else the label of the analysis module it belongs to. */
export function reprocessScopeLabelKey(key: string): string {
  const scopeKey = `reprocessScopes.items.${key}.label`
  return i18n.exists(scopeKey) ? scopeKey : analysisModuleLabelKeyForScope(key)
}

/** How long a notice with skippedScopesText stays: long enough to read the list. */
export const SKIPPED_SCOPES_NOTICE_MS = 15000

/** Names the parts a recompute of everything left out because they are not available on this server; null without any. */
export function skippedScopesText(scopes: readonly string[] | undefined): string | null {
  if (!scopes?.length) return null
  return i18n.t('reprocessScopes.skippedUnavailable', {
    scopes: formatList(scopes.map(key => i18n.t(reprocessScopeLabelKey(key)))),
  })
}

/** The notice about left-out parts as a toast; null when nothing was left out. */
export function skippedScopesToast(title: string, scopes: readonly string[] | undefined): Omit<Toast, 'id'> | null {
  const message = skippedScopesText(scopes)
  return message ? { type: 'info', title, message, duration: SKIPPED_SCOPES_NOTICE_MS } : null
}

export function analysisModuleDescriptionKeyForScope(key: string): string {
  return `settingsPage.analysis.modules.${analysisModuleNameForScope(key)}.description`
}

export function ScopeCheckboxList({
  selected,
  onToggle,
  layout = 'vertical',
  capabilities,
  workshopScopes = [],
  disabledKeys = NO_DISABLED_KEYS,
  workshopScopeFooter,
}: Props) {
  const { t, i18n } = useTranslation()
  const isInline = layout === 'inline'
  const visibleReprocessScopes = REPROCESS_SCOPE_KEYS.filter(key => scopeAvailable(capabilities, key))
  const visibleGeoScopes = GEO_SCOPE_KEYS.filter(key => scopeAvailable(capabilities, key))
  const scopeLabel = (key: string) => t(reprocessScopeLabelKey(key))
  const scopeDescription = (key: string) => {
    const scopeKey = `reprocessScopes.items.${key}.description`
    const moduleKey = analysisModuleDescriptionKeyForScope(key)
    return t(i18n.exists(scopeKey) ? scopeKey : moduleKey)
  }

  return (
    <div className={isInline ? 'flex flex-wrap gap-x-5 gap-y-1.5' : 'space-y-2'}>
      {visibleReprocessScopes.map(key => (
        <CheckboxItem
          key={key}
          label={scopeLabel(key)}
          description={scopeDescription(key)}
          checked={selected.has(key)}
          onChange={() => onToggle(key)}
          isInline={isInline}
          disabled={disabledKeys.has(key)}
        />
      ))}
      <p
        className={
          isInline
            ? 'w-full pt-1 text-xs text-neutral-400 dark:text-neutral-500'
            : 'pt-1 text-xs text-neutral-400 dark:text-neutral-500'
        }
      >
        {t('reprocessScopes.geoAsync')}
      </p>
      {visibleGeoScopes.map(key => (
        <CheckboxItem
          key={key}
          label={scopeLabel(key)}
          description={scopeDescription(key)}
          checked={selected.has(key)}
          onChange={() => onToggle(key)}
          isInline={isInline}
          disabled={disabledKeys.has(key)}
          badge={
            scopeRequiresML(key) ? (
              <span className="ml-1 text-xs font-medium text-purple-600 dark:text-purple-400">ML</span>
            ) : undefined
          }
        />
      ))}
      {workshopScopes.length > 0 && (
        // Its own groups: these scopes run through their own route, not the reprocess.
        // Each has a small heading and a visible explanation instead of a hover tooltip.
        <div
          className={
            isInline
              ? 'flex w-full flex-wrap gap-x-5 gap-y-1.5 border-t border-neutral-200 pt-2 dark:border-neutral-800'
              : 'space-y-2 border-t border-neutral-200 pt-2 dark:border-neutral-800'
          }
        >
          {workshopScopes.map(key => (
            <div
              key={key}
              role="group"
              aria-labelledby={`workshop-scope-${key}-heading`}
              className="w-full space-y-1.5"
            >
              <p id={`workshop-scope-${key}-heading`} className="text-xs text-neutral-400 dark:text-neutral-500">
                {t(`reprocessScopes.items.${key}.heading`)}
              </p>
              <CheckboxItem
                label={scopeLabel(key)}
                checked={selected.has(key)}
                onChange={() => onToggle(key)}
                isInline={isInline}
                disabled={disabledKeys.has(key)}
                describedBy={`workshop-scope-${key}-description`}
              />
              <p
                id={`workshop-scope-${key}-description`}
                className="text-xs leading-snug text-neutral-500 dark:text-neutral-400"
              >
                {scopeDescription(key)}
              </p>
              {workshopScopeFooter?.(key)}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
