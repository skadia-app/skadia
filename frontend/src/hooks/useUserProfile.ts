import { useQuery } from '@tanstack/react-query'
import { getUserProfile } from '@/api/settings'

export const USER_PROFILE_KEY = ['user-profile'] as const

/** The physiological profile of the signed-in account. */
export function useUserProfile() {
  return useQuery({ queryKey: USER_PROFILE_KEY, queryFn: getUserProfile })
}
