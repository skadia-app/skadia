import { useMemo } from 'react'
import { useAccountMapViewport } from '@/hooks/useAccountMapViewport'
import type { MapArea } from '@/lib/mapLayerArea'
import { shownArea } from '@/lib/mapViewport'
import { ANONYMOUS_USER_ID, useCurrentUserId } from '@/providers/UserProvider'

/** The section the main map showed last, null until it is known. */
export function useShownMapArea(): MapArea | null {
  const userId = useCurrentUserId()
  const ready = useAccountMapViewport(userId === ANONYMOUS_USER_ID ? undefined : userId)
  return useMemo(() => (ready ? shownArea() : null), [ready])
}
