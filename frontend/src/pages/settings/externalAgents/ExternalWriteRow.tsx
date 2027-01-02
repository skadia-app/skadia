import { useTranslation } from 'react-i18next'
import type { ExternalWriteArea, ExternalWriteTool } from '@/api/agentAccess'
import { SwitchRow } from '@/components/AgentRightsEditor'
import { formatList } from '@/lib/format'
import { EXTERNAL_AGENTS_KEY as KEY } from './externalAgents'

const APPROVALS = ['never', 'sometimes', 'always'] as const

interface ExternalWriteRowProps {
  area: ExternalWriteArea
  /** The access has this right, so it stays visible even if nothing can be changed at present. */
  stored: boolean
  readable: ReadonlySet<string>
  checked: boolean
  disabled: boolean
  onChange: (checked: boolean) => void
}

/** Lets a program change an area, and says what then runs at once and what waits for the user. */
export function ExternalWriteRow({ area, stored, readable, checked, disabled, onChange }: ExternalWriteRowProps) {
  const { t, i18n } = useTranslation()
  const tools = area.tools.filter(tool => tool.available)
  if (tools.length === 0 && !stored) return null
  const scopeLabel = (id: string) => t(`components.agentRights.scopes.${id}.label`)
  const open = readable.has(area.id)

  const toolName = (tool: ExternalWriteTool) => {
    const name = t(`components.agentRights.tools.${tool.name}`, { defaultValue: tool.name })
    const closed = tool.requires_areas.filter(id => !readable.has(id))
    return closed.length === 0
      ? name
      : t(`${KEY}.form.write.toolNeeds`, { tool: name, areas: closed.map(scopeLabel).join(', ') })
  }

  const noteKey = `${KEY}.form.write.notes.${area.id}`
  return (
    <SwitchRow
      label={t(`${KEY}.form.write.label`)}
      switchLabel={`${scopeLabel(area.id)}: ${t(`${KEY}.form.write.label`)}`}
      className="pb-3 pl-9 pr-4"
      checked={checked}
      disabled={disabled || !open}
      onChange={onChange}
      description={
        open ? (
          <div className="space-y-1">
            {APPROVALS.map(approval => {
              const names = tools.filter(tool => tool.approval === approval).map(toolName)
              return (
                names.length > 0 && (
                  <p key={approval}>
                    <span className="font-medium text-neutral-700 dark:text-neutral-300">
                      {t(`${KEY}.form.write.approval.${approval}`)}
                    </span>{' '}
                    {formatList(names)}
                  </p>
                )
              )
            })}
            {tools.length === 0 && <p>{t(`${KEY}.form.write.unavailable`)}</p>}
            {tools.length > 0 && i18n.exists(noteKey) && <p>{t(noteKey)}</p>}
          </div>
        ) : (
          t(`${KEY}.form.write.needsReading`)
        )
      }
    />
  )
}
