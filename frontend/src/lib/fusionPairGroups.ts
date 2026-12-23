export interface FusionPair {
  activityIdA: string
  activityIdB: string
  groupIdA?: string | null
  groupIdB?: string | null
}

/** How the two activities of a fusion candidate relate to recording groups. */
export type FusionPairGroups =
  /** Neither is in a group. */
  | { relation: 'ungrouped' }
  /** One is a member of `groupId`, `externalActivityId` is in no group. */
  | { relation: 'one-grouped'; groupId: string; externalActivityId: string }
  /** Both are in the same group already, so nothing is left to do. */
  | { relation: 'same-group' }
  | { relation: 'different-groups' }

export function fusionPairGroups({ activityIdA, activityIdB, groupIdA, groupIdB }: FusionPair): FusionPairGroups {
  // The API sends an empty or missing id for "no group".
  if (groupIdA && groupIdB) return { relation: groupIdA === groupIdB ? 'same-group' : 'different-groups' }
  if (groupIdA) return { relation: 'one-grouped', groupId: groupIdA, externalActivityId: activityIdB }
  if (groupIdB) return { relation: 'one-grouped', groupId: groupIdB, externalActivityId: activityIdA }
  return { relation: 'ungrouped' }
}
