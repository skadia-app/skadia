import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { getProfileDefaults, type ProfileDefaultsResponse } from '@/api/routes'
import { isFeatureUnavailableError } from '@/lib/deploymentCapabilities'
import { sameProfile, type ProfileConfig } from '@/lib/routingProfiles'
import { CAPABILITIES_QUERY_KEY } from './useCapabilities'

const profileDefaultsKey = (profile: string) => ['routing-profile-defaults', profile] as const

/**
 * Values of a built-in profile, for display and comparison. Routing does not
 * need them: the server applies them to every value a request leaves out.
 */
export function useRoutingProfileDefaults(profile: string, enabled = true) {
  const queryClient = useQueryClient()
  return useQuery({
    queryKey: profileDefaultsKey(profile),
    queryFn: async () => {
      try {
        return await getProfileDefaults(profile)
      } catch (err) {
        if (isFeatureUnavailableError(err)) {
          void queryClient.invalidateQueries({ queryKey: CAPABILITIES_QUERY_KEY })
        }
        throw err
      }
    },
    enabled,
  })
}

/** The values as far as they have been loaded. */
function loadedProfileDefaults(queryClient: QueryClient, profile: string) {
  return queryClient.getQueryData<ProfileDefaultsResponse>(profileDefaultsKey(profile))
}

/** Choosing a substitute explicitly confirms a new profile, even when its values are unchanged. */
export function alreadySelectedProfile(
  client: QueryClient,
  current: ProfileConfig,
  next: ProfileConfig,
  substitute: boolean,
) {
  return !substitute && sameProfile(next, current, loadedProfileDefaults(client, current.profile))
}
