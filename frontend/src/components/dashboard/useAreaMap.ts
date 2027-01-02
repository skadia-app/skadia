import { useQuery } from '@tanstack/react-query'
import { fetchAreaMap, type AreaMap } from '@/api/areaMap'
import { useDebounce } from '@/lib/useDebounce'
import { orNothing, pictureQuery } from './askAgain'

/** The map of an area, null without one. It has the same rules as the terrain picture. */
export function useAreaMap(query: string | null): AreaMap | null {
  const settled = useDebounce(query, 200)
  const wanted = query === null ? null : settled
  const { data } = useQuery({
    queryKey: ['area-map', wanted],
    queryFn: ({ signal }) => orNothing(fetchAreaMap(wanted!, signal)),
    enabled: wanted !== null,
    ...pictureQuery,
  })
  return (wanted === query && data) || null
}
