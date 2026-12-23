import { useCallback } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { Capabilities } from '@/api/routes'
import { loadedProfileDefaults } from '@/hooks/useRoutingProfileDefaults'
import { featureAvailable, featureReason } from '@/lib/deploymentCapabilities'
import { sameProfile, type ProfileConfig } from '@/lib/routingProfiles'
import { useToast } from '@/lib/toast'
import { hasOpenLegs, legKeys, withPendingLegs } from './legWork'
import { writeStoredProfile } from './profileNames'
import type { RoutingEngine } from './routingErrors'
import type { PlannerActions, RoutePlannerState } from './state'

/** Calculates all legs with changed settings. The way details of the old lines no longer apply. */
function withRecalculation(s: RoutePlannerState, settings: Partial<RoutePlannerState>): RoutePlannerState {
  return withPendingLegs({ ...s, routeStats: null, statsCache: {}, ...settings }, legKeys(s.waypoints))
}

export function useRouting({ getState, updateState }: PlannerActions, capabilities: Capabilities | undefined) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  // The old line stays visible until the new one arrives.
  const setProfileAndRecalculate = useCallback(
    (config: ProfileConfig) => {
      const current = getState().profileConfig
      if (sameProfile(config, current, loadedProfileDefaults(queryClient, current.profile))) return
      updateState(s =>
        withRecalculation(s, { profileConfig: config, dirtyEngines: { ...s.dirtyEngines, [s.routingEngine]: true } }),
      )
      writeStoredProfile(config.profile)
    },
    [getState, updateState, queryClient],
  )

  const setRoutingEngine = useCallback(
    (engine: RoutingEngine) => {
      if (engine === 'badrouter' && capabilities && !featureAvailable(capabilities, 'badrouter')) {
        const reason = featureReason(capabilities, 'badrouter') ?? t('routePlanner.hook.notAvailable')
        addToast({
          type: 'error',
          title: t('routePlanner.hook.badRouterUnavailable'),
          message: t('routePlanner.hook.savedBadRouterVisibleOnly', { reason }),
          duration: 5000,
        })
        return
      }
      updateState(s => {
        if (s.routingEngine === engine) return s
        // A saved route already has a line. Only reroute it for changed settings.
        if (s.editingRouteId !== null && s.segments.length > 0 && !s.dirtyEngines[engine] && !hasOpenLegs(s)) {
          return { ...s, routingEngine: engine }
        }
        return withRecalculation(s, { segments: [], routingEngine: engine })
      })
    },
    [capabilities, addToast, t, updateState],
  )

  const setBrouterProfile = useCallback(
    (profile: string) => {
      updateState(s => {
        const settings = { brouterProfile: profile, dirtyEngines: { ...s.dirtyEngines, brouter: true } }
        return s.routingEngine === 'brouter' && s.waypoints.length >= 2
          ? withRecalculation(s, { segments: [], ...settings })
          : { ...s, ...settings }
      })
    },
    [updateState],
  )

  return { setProfileAndRecalculate, setRoutingEngine, setBrouterProfile }
}
