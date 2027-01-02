import { useEffect } from 'react'
import type { Capabilities } from '@/api/routes'
import { featureMissing } from '@/lib/deploymentCapabilities'
import { withRenewedTokens } from './legWork'
import type { Planner, RoutePlannerState } from './state'

const isNewRoute = (s: RoutePlannerState) => s.loadedRoute === null && s.segments.length === 0

/** A new route uses BRouter when the built-in router is missing. Its pending legs stay pending. */
export function useAvailableEngine({ state, patch }: Planner, capabilities: Capabilities | undefined) {
  const badRouterMissing = featureMissing(capabilities, 'badrouter')

  const mustSwitch = badRouterMissing && state.routingEngine === 'badrouter' && isNewRoute(state)

  useEffect(() => {
    if (!mustSwitch) return
    const renewed = new Map<symbol, symbol>()
    patch(s =>
      s.routingEngine === 'badrouter' && isNewRoute(s)
        ? withRenewedTokens({ ...s, routingEngine: 'brouter', pathBans: null }, renewed)
        : s,
    )
  }, [mustSwitch, patch])
}
