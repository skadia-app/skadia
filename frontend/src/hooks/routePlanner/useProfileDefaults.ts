import { useCallback, useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getProfileDefaults as fetchProfileDefaults, type PlannedRoute } from '@/api/routes'
import { CAPABILITIES_QUERY_KEY, type useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable, isFeatureUnavailableError } from '@/lib/deploymentCapabilities'
import { cacheServerDefaults, getProfileDefaults } from '@/lib/routingProfiles'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'
import { useToast } from '@/lib/toast'
import type { PlannerActions } from './state'

const ROUTING_PROFILE_STORAGE_KEY = 'skadia-routing-profile'
const DEFAULT_ROUTING_PROFILE = 'hiking'
const LEGACY_PROFILE_DEFAULT_ALIASES: Record<string, string> = {
  outdoor: DEFAULT_ROUTING_PROFILE,
}

function profileDefaultsName(profile: string | null | undefined): string {
  if (!profile) return DEFAULT_ROUTING_PROFILE
  return LEGACY_PROFILE_DEFAULT_ALIASES[profile] ?? profile
}

function profileDefaultsNameForRoute(route: Pick<PlannedRoute, 'profile' | 'sport_type' | 'sub_type'>): string {
  const storedProfile = route.profile?.trim()
  if (storedProfile && storedProfile !== 'outdoor') return profileDefaultsName(storedProfile)

  const tuple = normalizeSportTuple(route.sport_type ?? '', route.sub_type ?? null)
  if (tuple.sportType === 'cycling') {
    if (tuple.subType === 'mountain' || tuple.subType === 'mountain_biking') return 'mtb'
    if (tuple.subType === 'gravel_cycling') return 'gravel'
    if (tuple.subType === 'road' || tuple.subType === 'road_cycling') return 'road'
    return 'trekking'
  }
  return DEFAULT_ROUTING_PROFILE
}

function readStoredProfile(): string {
  try {
    const stored = localStorage.getItem(ROUTING_PROFILE_STORAGE_KEY)
    if (stored && stored.length > 0) return profileDefaultsName(stored)
  } catch {
    // localStorage unavailable (SSR / private mode / quota) — fall through.
  }
  return DEFAULT_ROUTING_PROFILE
}

export function writeStoredProfile(name: string): void {
  try {
    localStorage.setItem(ROUTING_PROFILE_STORAGE_KEY, name)
  } catch {
    // Ignore — persistence is a UX polish, not critical.
  }
}

function clearStoredProfile(): void {
  try {
    localStorage.removeItem(ROUTING_PROFILE_STORAGE_KEY)
  } catch {
    // Ignore.
  }
}

export function useProfileDefaults(
  { getState, updateState }: PlannerActions,
  capabilities: ReturnType<typeof useCapabilities>,
  recalculateAll: () => Promise<void>,
) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const capabilitiesLoaded = capabilities.data !== undefined
  const capabilitiesFailed = capabilities.isError
  const badRouterAvailable = featureAvailable(capabilities.data, 'badrouter')
  // An initial navigation callback can load a route after capabilities resolve.
  const skipFetchRef = useRef(false)
  skipFetchRef.current = capabilitiesLoaded && !badRouterAvailable
  const usingFallbackProfileRef = useRef(false)
  const hydration = useRef<'idle' | 'pending' | 'ready'>('idle')

  // Fresh planning can proceed with just the profile name when defaults are unavailable.
  useEffect(() => {
    if ((!capabilitiesLoaded && !capabilitiesFailed) || badRouterAvailable) return
    const fallbackProfile = readStoredProfile()
    const s = getState()
    const nextEngine =
      s.routingEngine === 'badrouter' && s.editingRouteId === null && s.segments.length === 0
        ? ('brouter' as const)
        : s.routingEngine
    const needsFallbackConfig = s.profileConfig === null
    if (!needsFallbackConfig && nextEngine === s.routingEngine) return
    const shouldRoutePendingWaypoints =
      needsFallbackConfig && s.editingRouteId === null && s.segments.length === 0 && s.waypoints.length >= 2
    if (needsFallbackConfig) usingFallbackProfileRef.current = true
    updateState(prev => ({
      ...prev,
      routingEngine: nextEngine,
      profileConfig: needsFallbackConfig ? { profile: fallbackProfile } : prev.profileConfig,
    }))
    // Waypoints set before any profile existed are routed now that one exists.
    if (shouldRoutePendingWaypoints) void recalculateAll()
  }, [capabilitiesLoaded, capabilitiesFailed, badRouterAvailable])

  useEffect(() => {
    if (hydration.current !== 'idle' || !capabilitiesLoaded || !badRouterAvailable) return
    const state = getState()
    if (state.editingRouteId !== null || state.segments.length > 0) return
    if (state.profileConfig !== null && !usingFallbackProfileRef.current) {
      hydration.current = 'ready'
      return
    }
    hydration.current = 'pending'
    const storedProfile = readStoredProfile()
    const hydrate = async (profile: string) => {
      const response = await fetchProfileDefaults(profile)
      cacheServerDefaults(profile, response)
      hydration.current = 'ready'

      // A route, draft or explicit profile may have arrived during the request.
      const current = getState()
      if (current.editingRouteId !== null || current.segments.length > 0) return
      if (current.profileConfig !== null && !usingFallbackProfileRef.current) return
      const fresh = getProfileDefaults(profile)
      if (!fresh) return
      usingFallbackProfileRef.current = false
      updateState(s => ({ ...s, profileConfig: fresh }))
      if (current.waypoints.length >= 2) void recalculateAll()
    }

    hydrate(storedProfile)
      .catch(err => {
        if (isFeatureUnavailableError(err) || storedProfile === DEFAULT_ROUTING_PROFILE) throw err
        clearStoredProfile()
        return hydrate(DEFAULT_ROUTING_PROFILE)
      })
      .catch(err => {
        hydration.current = 'idle'
        if (isFeatureUnavailableError(err)) {
          void queryClient.invalidateQueries({ queryKey: CAPABILITIES_QUERY_KEY })
          if (getState().profileConfig !== null) return
          usingFallbackProfileRef.current = true
          updateState(s => ({ ...s, profileConfig: { profile: storedProfile } }))
          return
        }
        addToast({
          type: 'error',
          title: t('routePlanner.hook.profileDefaultsLoadFailed'),
          message: t('routePlanner.hook.reloadPage'),
          duration: 0,
        })
      })
  }, [capabilitiesLoaded, badRouterAvailable])

  // Loading a route never recalculates its geometry just because defaults arrived.
  return useCallback(
    (route: PlannedRoute, editingRouteId: string | null) => {
      const profile = profileDefaultsNameForRoute(route)
      const cached = getProfileDefaults(profile)
      const skipFetch = skipFetchRef.current
      if (cached || skipFetch) {
        usingFallbackProfileRef.current = !cached
      } else {
        const segmentsSnapshot = route.segments
        const stillCurrent = () => {
          const s = getState()
          // Drafts have no persisted identity, so also check the loaded segment list.
          return s.editingRouteId === editingRouteId && (editingRouteId !== null || s.segments === segmentsSnapshot)
        }
        fetchProfileDefaults(profile)
          .then(response => {
            cacheServerDefaults(profile, response)
            if (!stillCurrent()) return
            const fresh = getProfileDefaults(profile)
            if (!fresh) return
            usingFallbackProfileRef.current = false
            updateState(s => ({ ...s, profileConfig: fresh }))
          })
          .catch(err => {
            if (isFeatureUnavailableError(err)) {
              void queryClient.invalidateQueries({ queryKey: CAPABILITIES_QUERY_KEY })
              if (!stillCurrent()) return
              usingFallbackProfileRef.current = true
              updateState(s => ({ ...s, profileConfig: { profile } }))
              return
            }
            addToast({
              type: 'error',
              title: t('routePlanner.hook.profileDefaultsLoadFailed'),
              message: t('routePlanner.hook.profileLoadFailedMessage', { profile }),
              duration: 0,
            })
          })
      }

      return { profile, cached, skipFetch }
    },
    [getState, updateState, queryClient, addToast, t],
  )
}
