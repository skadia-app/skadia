import { useQuery } from '@tanstack/react-query'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { loadOverlayService } from '@/lib/overlayService'

/** What the service of an overlay says about its layers. It is asked again after `staleTime`. */
export function useOverlayService(
  layer: MapLayer | UserMapLayer,
  { enabled, staleTime }: { enabled: boolean; staleTime: number },
) {
  return useQuery({
    queryKey: ['map-overlay-service', layer.url_template],
    queryFn: ({ signal }) => loadOverlayService(layer, signal),
    enabled,
    staleTime,
    retry: false,
    refetchOnWindowFocus: false,
    // Without a network it says so at once instead of loading later.
    networkMode: 'always',
  })
}
