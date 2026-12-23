import { useQuery } from '@tanstack/react-query'
import { fetchGear } from '@/api/gear'
import { getGearDuplicateCandidates } from '@/api/gearMerge'
import type { Gear } from '@/api/types'

/** Equipment that may be recorded twice, as pairs of entries that both still exist. */
export function useGearDuplicates() {
  const suggestions = useQuery({ queryKey: ['gear-duplicate-candidates'], queryFn: getGearDuplicateCandidates })
  const gear = useQuery({ queryKey: ['gear'], queryFn: () => fetchGear(undefined) })
  const byId = new Map(gear.data?.map(item => [item.id, item]))
  /** The two entries of a pair, or nothing once one of them is gone. */
  const both = ([a, b]: readonly [string, string]): [Gear, Gear][] => {
    const x = byId.get(a)
    const y = byId.get(b)
    return x && y ? [[x, y]] : []
  }
  return { suggestions, gear, both, pairs: (suggestions.data ?? []).flatMap(both) }
}
