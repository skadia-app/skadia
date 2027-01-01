import { useCallback, useEffect, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import type { SegmentVersions } from '@/api/segments'
import {
  addressAfter,
  anchoredDirection,
  anchorRide,
  NO_FILTERS,
  readWishes,
  resolveSelection,
  type OwnTime,
  type ResolvedSelection,
  type RideAnchor,
  type SelectionSources,
  type SelectionWishes,
} from '@/lib/segmentSelection'
import { useAccountToday } from '@/providers/UserProvider'

export interface SegmentSelectionInput {
  segment: (SelectionSources['segment'] & { id: string }) | undefined
  signedIn: boolean
  /** Undefined until both have answered or failed. What failed is missing. */
  answers:
    | {
        /** All own times, without period and filters. */
        performances?: { performances: OwnTime[]; filterable?: boolean }
        versions?: SegmentVersions
      }
    | undefined
}

export interface SegmentSelectionState {
  /** Null as long as it is open what there is to choose from. */
  resolved: ResolvedSelection | null
  sources: SelectionSources | null
  change: (change: SelectionWishes) => void
  reset: () => void
  /** To be called when the answer to a filtered request shows that its server ignored the filters. */
  dropFilters: () => void
}

const NO_TIMES: OwnTime[] = []

/**
 * The selection of the segment page, kept in the address. A choice replaces the
 * address, so that going back leaves the page.
 */
export function useSegmentSelection({ segment, signedIn, answers }: SegmentSelectionInput): SegmentSelectionState {
  const [params, setParams] = useSearchParams()
  const today = useAccountToday()
  const [anchored, setAnchored] = useState<{ segmentId: string; anchor: RideAnchor }>()
  // Kept until the page is left: asking again would switch the fields on and off.
  const [unfilteredId, setUnfilteredId] = useState<string>()
  const segmentId = segment?.id

  const sources = useMemo((): SelectionSources | null => {
    const { performances, versions } = answers ?? {}
    if (!segment || (!performances && !versions)) return null
    const filterable =
      unfilteredId !== segment.id &&
      (!performances || !!performances.filterable) &&
      !versions?.sports?.some(sport => sport.groups.some(group => !group.filters))
    return { segment, signedIn, own: signedIn ? performances?.performances : NO_TIMES, versions, filterable }
  }, [segment, signedIn, answers, unfilteredId])

  const requested = useMemo(() => readWishes(params), [params])
  const anchor = anchored?.segmentId === segmentId ? anchored?.anchor : undefined
  const direction = anchoredDirection(anchor, sources?.own, requested) ?? requested.direction
  const turned = direction !== requested.direction
  const wishes = useMemo(() => ({ ...requested, direction }), [requested, direction])
  const resolved = useMemo(() => sources && resolveSelection(sources, wishes, today), [sources, wishes, today])

  function write(change: SelectionWishes) {
    if (!sources) return
    setParams(prev => addressAfter(prev, sources, wishes, change, today), { replace: true, preventScrollReset: true })
  }

  useEffect(() => {
    if (!segmentId || !sources || !resolved) return
    if (turned) {
      write({ direction })
      return
    }
    // Only a direction somebody chose stays with its rides.
    const next =
      requested.direction === resolved.selection.direction && !anchorHolds(anchor, sources, resolved)
        ? anchorRide(sources, resolved.selection)
        : undefined
    if (next) setAnchored({ segmentId, anchor: next })
  }, [segmentId, sources, resolved, requested, direction, turned, anchor])

  const dropFilters = useCallback(() => setUnfilteredId(segmentId), [segmentId])

  return {
    resolved,
    sources,
    change: write,
    reset: () => write(NO_FILTERS),
    dropFilters,
  }
}

/** The anchor belongs to the selection, and its ride is still there. */
function anchorHolds(anchor: RideAnchor | undefined, { own }: SelectionSources, { selection }: ResolvedSelection) {
  return anchoredDirection(anchor, own, { sport: selection.sport, direction: selection.direction }) !== undefined
}
