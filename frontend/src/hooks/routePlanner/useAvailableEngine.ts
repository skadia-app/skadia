import { useEffect } from 'react'
import type { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import type { PlannerActions } from './state'

/** Nothing is routed before it is known which routers exist, or that this cannot be found out. */
export const routersKnown = (capabilities: ReturnType<typeof useCapabilities>) =>
  // Unlike isError, the counter keeps its value while the query is tried again.
  capabilities.data !== undefined || capabilities.errorUpdateCount > 0

/** A new route uses BRouter when the built-in router is missing. */
export function useAvailableEngine(
  { getState, updateState }: PlannerActions,
  capabilities: ReturnType<typeof useCapabilities>,
  recalculateAll: () => Promise<void>,
) {
  const known = routersKnown(capabilities)
  const badRouterAvailable = featureAvailable(capabilities.data, 'badrouter')

  useEffect(() => {
    if (!known) return
    const { editingRouteId, segments, waypoints } = getState()
    if (editingRouteId !== null || segments.length > 0) return
    if (!badRouterAvailable) {
      updateState(s => (s.routingEngine === 'badrouter' ? { ...s, routingEngine: 'brouter' } : s))
    }
    // Waypoints that were set before.
    if (waypoints.length >= 2) void recalculateAll()
  }, [known, badRouterAvailable])
}
