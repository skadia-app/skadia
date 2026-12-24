import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { type AgentRights, getAgentRightsCatalog, getAssistantAccess, updateAssistantAccess } from '@/api/agentAccess'
import AgentRightsEditor from '@/components/AgentRightsEditor'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { Spinner } from '@/components/ui/Spinner'
import { useToast } from '@/lib/toast'

const ACCESS_KEY = ['agent-access', 'assistant'] as const

function sameNames(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every(name => b.includes(name))
}

function sameRights(a: AgentRights, b: AgentRights): boolean {
  return (
    a.write_enabled === b.write_enabled &&
    sameNames(a.read_scopes, b.read_scopes) &&
    sameNames(a.allowed_write_tools, b.allowed_write_tools)
  )
}

/** Loads and saves what the assistant in the chat may read and change. */
export default function AssistantAccessSettings() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const [draft, setDraft] = useState<AgentRights | null>(null)
  const catalog = useQuery({ queryKey: ['agent-rights-catalog'], queryFn: getAgentRightsCatalog })
  const access = useQuery({ queryKey: ACCESS_KEY, queryFn: getAssistantAccess })

  const mutation = useMutation({
    mutationFn: ({ read_scopes, write_enabled, allowed_write_tools }: AgentRights) =>
      updateAssistantAccess({ read_scopes, write_enabled, allowed_write_tools }),
    onSuccess: saved => {
      queryClient.setQueryData(ACCESS_KEY, saved)
      setDraft(null)
      addToast({ type: 'success', title: t('components.agentRights.toasts.saved') })
    },
    onError: () => {
      addToast({ type: 'error', title: t('components.agentRights.toasts.saveFailed'), duration: 0 })
    },
  })

  const loaded = catalog.data !== undefined && access.data !== undefined
  const isDirty = draft !== null && access.data !== undefined && !sameRights(draft, access.data)

  return (
    <SettingsSection
      title={t('components.agentRights.title')}
      description={t('components.agentRights.description')}
      className="space-y-6"
    >
      {!loaded &&
        (catalog.isError || access.isError ? (
          <p role="alert" className="text-sm text-red-500 dark:text-red-400">
            {t('components.agentRights.loadError')}
          </p>
        ) : (
          <Spinner />
        ))}
      {loaded && (
        <>
          <AgentRightsEditor
            catalog={catalog.data}
            value={draft ?? access.data}
            onChange={setDraft}
            disabled={mutation.isPending}
          />
          <div className="flex items-center justify-end gap-3 border-t border-neutral-100 dark:border-neutral-800 pt-4">
            {isDirty && (
              <button
                type="button"
                onClick={() => setDraft(null)}
                disabled={mutation.isPending}
                className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 underline disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
              >
                {t('common.cancel')}
              </button>
            )}
            <button
              type="button"
              onClick={() => draft && mutation.mutate(draft)}
              disabled={!isDirty || mutation.isPending}
              className="px-4 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors"
            >
              {mutation.isPending ? t('common.saving') : t('common.save')}
            </button>
          </div>
        </>
      )}
    </SettingsSection>
  )
}
