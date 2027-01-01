import { useQuery } from '@tanstack/react-query'
import { getAgentRightsCatalog } from '@/api/agentAccess'

export const AGENT_RIGHTS_CATALOG_KEY = ['agent-rights-catalog'] as const

/** What agents can be allowed to read and change in this installation. */
export function useAgentRightsCatalog() {
  return useQuery({ queryKey: AGENT_RIGHTS_CATALOG_KEY, queryFn: getAgentRightsCatalog })
}
