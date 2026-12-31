import { isImportedLift, type Segment } from '@/api/segments'

/** The lists of times on the page of a segment. The names stand in the address as well. */
export type SegmentTab = 'mine' | 'leaderboard'

export const SEGMENT_TAB_PARAM = 'tab'

/** The lists there are for a viewer. Private segments and lifts from map data have no leaderboard. */
export function segmentTabs(
  segment: Pick<Segment, 'segment_type' | 'osm_lift_id' | 'visibility'>,
  signedIn: boolean,
): SegmentTab[] {
  const tabs: SegmentTab[] = []
  if (signedIn) tabs.push('mine')
  if (segment.visibility !== 'private' && !isImportedLift(segment)) tabs.push('leaderboard')
  return tabs
}

/** Where a link to the comparison of a segment leads: its leaderboard, or the own times without one. */
export function comparisonTab(segment: Parameters<typeof segmentTabs>[0]): SegmentTab {
  return segmentTabs(segment, true).at(-1) ?? 'mine'
}

/** The tab from the address if it exists here, else the own times if there may be any. */
export function activeSegmentTab(
  tabs: readonly SegmentTab[],
  requested: string | null | undefined,
  hasOwnTimes: boolean | undefined,
): SegmentTab | undefined {
  return tabs.find(tab => tab === requested) ?? (hasOwnTimes === false ? tabs.at(-1) : tabs[0])
}
