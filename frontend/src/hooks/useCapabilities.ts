import { useQuery } from '@tanstack/react-query'
import { getCapabilities, type Capabilities } from '@/api/routes'

export const CAPABILITIES_QUERY_KEY = ['capabilities'] as const
export const CAPABILITIES_STALE_TIME_MS = 30_000

/**
 * Refetch interval of the capabilities while a map is open. Their geodata
 * version keys the tile requests; users who do not see the system jobs
 * (non-admins) never get the refetch at the end of a geodata run, so an open
 * map picks up a new version this way. Vector tiles a map has already loaded
 * are not reloaded; only later tile requests carry the new version.
 */
export const CAPABILITIES_MAP_REFETCH_MS = 5 * 60_000

export interface UseCapabilitiesOptions {
  /** The caller renders a map: refetch every `CAPABILITIES_MAP_REFETCH_MS` while it is mounted. */
  whileMapOpen?: boolean
}

/**
 * Single source of truth for capability lookups across the app.
 * Keep this short enough for artifact availability changes to settle without a
 * page reload after admins add/remove local data files.
 */
export function useCapabilities(options: UseCapabilitiesOptions = {}) {
  return useQuery<Capabilities>({
    queryKey: CAPABILITIES_QUERY_KEY,
    queryFn: getCapabilities,
    staleTime: CAPABILITIES_STALE_TIME_MS,
    refetchInterval: options.whileMapOpen ? CAPABILITIES_MAP_REFETCH_MS : false,
  })
}
