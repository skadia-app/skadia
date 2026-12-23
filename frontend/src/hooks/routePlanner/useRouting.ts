import { useCallback } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { Capabilities } from '@/api/routes'
import { loadedProfileDefaults } from '@/hooks/useRoutingProfileDefaults'
import { featureMissing, featureReason } from '@/lib/deploymentCapabilities'
import { sameProfile, type ProfileConfig } from '@/lib/routingProfiles'
import { useToast } from '@/lib/toast'
import { withRecalculation, withRoutingEngine } from './legWork'
import { writeStoredProfile } from './profileNames'
import type { RoutingEngine } from './routingErrors'
import type { Planner } from './state'

export function useRouting({ getState, commit }: Planner, capabilities: Capabilities | undefined) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  // The old line stays visible until the new one arrives.
  const setProfileAndRecalculate = useCallback(
    (config: ProfileConfig) => {
      const current = getState().profileConfig
      if (sameProfile(config, current, loadedProfileDefaults(queryClient, current.profile))) return
      commit('changeProfile', s =>
        withRecalculation({
          ...s,
          profileConfig: config,
          dirtyEngines: { ...s.dirtyEngines, [s.routingEngine]: true },
        }),
      )
      writeStoredProfile(config.profile)
    },
    [getState, commit, queryClient],
  )

  const setRoutingEngine = useCallback(
    (engine: RoutingEngine) => {
      if (engine === 'badrouter' && featureMissing(capabilities, 'badrouter')) {
        const reason = featureReason(capabilities, 'badrouter') ?? t('routePlanner.hook.notAvailable')
        addToast({
          type: 'error',
          title: t('routePlanner.hook.badRouterUnavailable'),
          message: t('routePlanner.hook.savedBadRouterVisibleOnly', { reason }),
          duration: 5000,
        })
        return
      }
      commit('changeEngine', s => withRoutingEngine(s, engine))
    },
    [capabilities, addToast, t, commit],
  )

  const setBrouterProfile = useCallback(
    (profile: string) => {
      commit('changeProfile', s => {
        if (s.brouterProfile === profile) return s
        const next = { ...s, brouterProfile: profile, dirtyEngines: { ...s.dirtyEngines, brouter: true } }
        return s.routingEngine === 'brouter' && s.waypoints.length >= 2 ? withRecalculation(next, true) : next
      })
    },
    [commit],
  )

  return { setProfileAndRecalculate, setRoutingEngine, setBrouterProfile }
}
