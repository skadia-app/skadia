import { type ReactNode, useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { AgentRights, AgentRightsCatalog, CatalogReadScope, CatalogWriteTool } from '@/api/agentAccess'
import Toggle from '@/components/Toggle'

const KEY = 'components.agentRights'
const BOX =
  'rounded-lg border border-neutral-200 dark:border-neutral-800 divide-y divide-neutral-100 dark:divide-neutral-800/80'

interface AgentRightsEditorProps {
  catalog: AgentRightsCatalog
  value: AgentRights
  onChange: (next: AgentRights) => void
  disabled?: boolean
}

export function withName(list: string[], name: string, included: boolean): string[] {
  const rest = list.filter(item => item !== name)
  return included ? [...rest, name] : rest
}

interface SwitchRowProps {
  label: string
  /** Name of the switch where the label alone is ambiguous. */
  switchLabel?: string
  description: ReactNode
  checked: boolean
  disabled?: boolean
  className?: string
  onChange: (checked: boolean) => void
}

export function SwitchRow({
  label,
  switchLabel = label,
  description,
  checked,
  disabled,
  className = '',
  onChange,
}: SwitchRowProps) {
  const descriptionId = useId()
  return (
    <div className={`flex items-start justify-between gap-4 ${className}`}>
      <div className="min-w-0 flex-1">
        <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{label}</div>
        <div id={descriptionId} className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {description}
        </div>
      </div>
      <Toggle
        checked={checked}
        onChange={onChange}
        disabled={disabled}
        aria-label={switchLabel}
        aria-describedby={descriptionId}
      />
    </div>
  )
}

interface AgentReadScopesEditorProps {
  scopes: CatalogReadScope[]
  value: string[]
  onChange: (next: string[]) => void
  disabled?: boolean
  /** Replaces the description of single scopes where the general one does not fit. */
  descriptions?: Readonly<Record<string, string>>
  /** Replaces the heading and its text where the list holds more than what may be read. */
  heading?: { title: string; description: string }
  /** Further content below an area. */
  renderBelow?: (scope: CatalogReadScope) => ReactNode
}

/** Sets what an agent may read. */
export function AgentReadScopesEditor({
  scopes,
  value,
  onChange,
  disabled = false,
  descriptions = {},
  heading,
  renderBelow,
}: AgentReadScopesEditorProps) {
  const { t } = useTranslation()
  const readable = new Set(value)

  const scopeRow = (scope: CatalogReadScope) => (
    <SwitchRow
      key={scope.id}
      label={t(`${KEY}.scopes.${scope.id}.label`)}
      description={descriptions[scope.id] ?? t(`${KEY}.scopes.${scope.id}.description`)}
      checked={readable.has(scope.id)}
      disabled={disabled || (scope.parent !== undefined && !readable.has(scope.parent))}
      className={scope.parent === undefined ? 'px-4 py-3' : 'pb-3 pl-9 pr-4'}
      onChange={checked => onChange(withName(value, scope.id, checked))}
    />
  )

  return (
    <div className="space-y-3">
      <div>
        <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
          {heading?.title ?? t(`${KEY}.read.title`)}
        </h3>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-1">
          {heading?.description ?? t(`${KEY}.read.description`)}
        </p>
      </div>
      <div className={BOX}>
        {scopes
          .filter(scope => scope.parent === undefined && scope.available)
          .map(scope => (
            <div key={scope.id}>
              {scopeRow(scope)}
              {scopes.filter(option => option.parent === scope.id && option.available).map(scopeRow)}
              {renderBelow?.(scope)}
            </div>
          ))}
      </div>
    </div>
  )
}

/**
 * Sets what an agent may read and change. Scopes and tools come from the
 * catalog of the server; this component knows neither of them by name.
 */
export default function AgentRightsEditor({ catalog, value, onChange, disabled = false }: AgentRightsEditorProps) {
  const { t } = useTranslation()
  const noteId = useId()
  const readable = new Set(value.read_scopes)
  const allowed = new Set(value.allowed_write_tools)
  const scopeLabel = (id: string) => t(`${KEY}.scopes.${id}.label`)

  const groups = catalog.read_scopes
    .map(scope => ({
      area: scope.id,
      tools: catalog.write_tools.filter(tool => tool.area === scope.id && tool.available),
    }))
    .filter(group => group.tools.length > 0)

  const closedAreas = (tool: CatalogWriteTool) => tool.requires_areas.filter(area => !readable.has(area))
  const setTools = (tools: CatalogWriteTool[], included: boolean) =>
    onChange({
      ...value,
      allowed_write_tools: tools.reduce(
        (list, tool) => (included === list.includes(tool.name) ? list : withName(list, tool.name, included)),
        value.allowed_write_tools,
      ),
    })
  const needsNote = (areas: string[]) => t(`${KEY}.needsAreas`, { areas: areas.map(scopeLabel).join(', ') })

  return (
    <>
      <AgentReadScopesEditor
        scopes={catalog.read_scopes}
        value={value.read_scopes}
        onChange={read_scopes => onChange({ ...value, read_scopes })}
        disabled={disabled}
      />

      <div className="space-y-3">
        <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{t(`${KEY}.write.title`)}</h3>
        <SwitchRow
          label={t(`${KEY}.write.label`)}
          description={t(`${KEY}.write.description`)}
          checked={value.write_enabled}
          disabled={disabled}
          onChange={checked => onChange({ ...value, write_enabled: checked })}
        />
        {groups.length > 0 && (
          <div className={`${BOX} transition-opacity ${value.write_enabled ? '' : 'opacity-60'}`}>
            {groups.map(({ area, tools }) => {
              const areaClosed = !readable.has(area)
              const usable = tools.filter(tool => closedAreas(tool).length === 0)
              const active = usable.filter(tool => allowed.has(tool.name)).length
              const allSelected = usable.length > 0 && active === usable.length
              const groupDisabled = disabled || !value.write_enabled || usable.length === 0
              const toggleLabel = t(`${KEY}.${allSelected ? 'deselectAll' : 'selectAll'}`)
              return (
                <fieldset key={area} className="p-4">
                  <legend className="sr-only">{scopeLabel(area)}</legend>
                  <div className="flex items-center justify-between gap-3 mb-3">
                    <div
                      aria-hidden="true"
                      className="flex items-center gap-2 text-sm font-medium text-neutral-900 dark:text-neutral-100"
                    >
                      <span>{scopeLabel(area)}</span>
                      <span className="text-xs font-normal tabular-nums text-neutral-500 dark:text-neutral-400">
                        {active}/{tools.length}
                      </span>
                    </div>
                    {tools.length > 1 && (
                      <button
                        type="button"
                        disabled={groupDisabled}
                        aria-label={`${toggleLabel}: ${scopeLabel(area)}`}
                        onClick={() => setTools(usable, !allSelected)}
                        className="text-xs font-medium text-neutral-500 dark:text-neutral-400 hover:text-neutral-800 dark:hover:text-neutral-200 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
                      >
                        {toggleLabel}
                      </button>
                    )}
                  </div>
                  {areaClosed && (
                    <p className="-mt-1 mb-3 text-xs text-neutral-500 dark:text-neutral-400">{needsNote([area])}</p>
                  )}
                  <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-x-6 gap-y-2">
                    {tools.map(tool => {
                      const missing = closedAreas(tool)
                      const others = missing.filter(id => id !== area)
                      const toolDisabled = disabled || !value.write_enabled || missing.length > 0
                      return (
                        <label
                          key={tool.name}
                          className={`flex items-start gap-2.5 text-sm text-neutral-700 dark:text-neutral-300 ${
                            toolDisabled
                              ? 'cursor-not-allowed'
                              : 'cursor-pointer hover:text-neutral-950 dark:hover:text-neutral-100 transition-colors'
                          }`}
                        >
                          <input
                            type="checkbox"
                            className="mt-0.5 h-4 w-4 shrink-0 rounded border-neutral-300 accent-accent-DEFAULT focus:ring-accent-DEFAULT disabled:cursor-not-allowed"
                            aria-label={t(`${KEY}.tools.${tool.name}`)}
                            aria-describedby={others.length > 0 ? `${noteId}-${tool.name}` : undefined}
                            checked={allowed.has(tool.name)}
                            disabled={toolDisabled}
                            onChange={e => setTools([tool], e.target.checked)}
                          />
                          <span className={`leading-snug ${missing.length > 0 ? 'opacity-60' : ''}`}>
                            {t(`${KEY}.tools.${tool.name}`)}
                            {others.length > 0 && (
                              <span id={`${noteId}-${tool.name}`} className="block text-xs">
                                {needsNote(others)}
                              </span>
                            )}
                          </span>
                        </label>
                      )
                    })}
                  </div>
                </fieldset>
              )
            })}
          </div>
        )}
      </div>
    </>
  )
}
