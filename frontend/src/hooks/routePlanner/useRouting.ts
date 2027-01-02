import { useCallback } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { Capabilities } from '@/api/routes'
import { alreadySelectedProfile } from '@/hooks/useRoutingProfileDefaults'
import { featureMissing, featureReason } from '@/lib/deploymentCapabilities'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { useToast } from '@/lib/toast'
import { withPathBanChoice, withRecalculation, withRoutingEngine } from './legWork'
import { bikeProfile } from './pathBans'
import { writeStoredProfile } from './profileNames'
import type { RoutingEngine } from './routingErrors'
import type { Planner } from './state'
import type { EditOriginalOptions } from './useWaypointEditing'

export function useRouting({ getState, commit }: Planner, capabilities: Capabilities | undefined) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  // Keep the old line while calculating unless it may rely on a cycling ban exception.
  const setProfileAndRecalculate = useCallback(
    (config: ProfileConfig, options?: EditOriginalOptions) => {
      const { profileConfig, substituteProfiles } = getState()
      if (alreadySelectedProfile(queryClient, profileConfig, config, substituteProfiles.badrouter)) return
      commit('changeProfile', s =>
        withRecalculation(
          {
            ...withPathBanChoice(s, Boolean(s.pathBans) && bikeProfile(config.profile)),
            profileConfig: config,
            lineProfile: undefined,
            substituteProfiles: { ...s.substituteProfiles, badrouter: false },
            dirtyEngines: { ...s.dirtyEngines, [s.routingEngine]: true },
          },
          Boolean(s.pathBans) && !bikeProfile(config.profile),
          Boolean(options?.replaceOriginals),
        ),
      )
      writeStoredProfile(config.profile)
    },
    [getState, commit, queryClient],
  )

  const setRoutingEngine = useCallback(
    (engine: RoutingEngine, options?: EditOriginalOptions) => {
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
      commit('changeEngine', s => withRoutingEngine(s, engine, Boolean(options?.replaceOriginals)))
    },
    [capabilities, addToast, t, commit],
  )

  const setBrouterProfile = useCallback(
    (profile: string, options?: EditOriginalOptions) => {
      commit('changeProfile', s => {
        if (!s.substituteProfiles.brouter && s.brouterProfile === profile) return s
        const next = {
          ...s,
          brouterProfile: profile,
          lineProfile: undefined,
          substituteProfiles: { ...s.substituteProfiles, brouter: false },
          dirtyEngines: { ...s.dirtyEngines, brouter: true },
        }
        return s.routingEngine === 'brouter' && s.waypoints.length >= 2
          ? withRecalculation(next, true, Boolean(options?.replaceOriginals))
          : next
      })
    },
    [commit],
  )

  return { setProfileAndRecalculate, setRoutingEngine, setBrouterProfile }
}
