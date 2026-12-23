import { describe, expect, it } from 'vitest'
import { fusionPairGroups } from './fusionPairGroups'

const pair = { activityIdA: 'a', activityIdB: 'b' }

describe('fusionPairGroups', () => {
  it.each([
    [undefined, null, { relation: 'ungrouped' }],
    ['', '', { relation: 'ungrouped' }],
    ['g', null, { relation: 'one-grouped', groupId: 'g', externalActivityId: 'b' }],
    [null, 'g', { relation: 'one-grouped', groupId: 'g', externalActivityId: 'a' }],
    ['g', 'g', { relation: 'same-group' }],
    ['g', 'h', { relation: 'different-groups' }],
  ])('groups %s and %s', (groupIdA, groupIdB, expected) => {
    expect(fusionPairGroups({ ...pair, groupIdA, groupIdB })).toEqual(expected)
  })
})
