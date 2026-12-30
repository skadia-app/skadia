import type { WorkshopIdentityInput } from '@/api/workshop'
import { withoutEmptyValues } from '@/lib/emptyValue'

export const handlebarRemoteType = 'bike.handlebar_remote'
export const remoteFunctionsKey = 'bike.remote_functions'

export function remoteFunctionsOf(identity: Pick<WorkshopIdentityInput, 'attributes'> | undefined): string[] {
  const value = identity?.attributes?.[remoteFunctionsKey]
  return Array.isArray(value) ? value.filter(item => typeof item === 'string') : []
}

/** An explicit empty function selection overrides any configured default. */
export function withExplicitRemoteFunctions(fields: Record<string, unknown>) {
  const attributes = withoutEmptyValues(fields)
  const selection = fields[remoteFunctionsKey]
  if (Array.isArray(selection) && selection.length === 0) attributes[remoteFunctionsKey] = selection
  return attributes
}
