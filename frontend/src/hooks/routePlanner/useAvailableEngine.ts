import { useEffect } from 'react'
import type { Capabilities } from '@/api/routes'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { withPendingLegs } from './legWork'
import type { RoutePlannerState, usePlannerState } from './state'

const isNewRoute = (s: RoutePlannerState) => s.editingRouteId === null && s.segments.length === 0

/** A new route uses BRouter when the built-in router is missing. Its pending legs stay pending. */
export function useAvailableEngine(
  { state, updateState }: ReturnType<typeof usePlannerState>,
  capabilities: Capabilities | undefined,
) {
  const badRouterMissing = capabilities !== undefined && !featureAvailable(capabilities, 'badrouter')

  const mustSwitch = badRouterMissing && state.routingEngine === 'badrouter' && isNewRoute(state)

  useEffect(() => {
    if (!mustSwitch) return
    updateState(s =>
      s.routingEngine === 'badrouter' && isNewRoute(s)
        ? withPendingLegs({ ...s, routingEngine: 'brouter' }, Object.keys(s.pendingLegs))
        : s,
    )
  }, [mustSwitch, updateState])
}
