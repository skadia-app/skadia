import { describe, expect, it, vi } from 'vitest'

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: apiClientMock,
  apiUpload: vi.fn(),
}))

import {
  assignActivitiesToTag,
  getTagDeleteImpact,
  getTagMergePreview,
  mergeTags,
  unassignActivitiesFromTag,
} from '@/api/tags'

describe('tags API activity assignment', () => {
  it('can defer activity file refresh for batched tag edits', async () => {
    apiClientMock.mockResolvedValue(undefined)

    await assignActivitiesToTag('tag-1', ['act-1'], { deferActivityFileRefresh: true })
    await unassignActivitiesFromTag('tag-2', ['act-1'], { deferActivityFileRefresh: true })

    expect(apiClientMock).toHaveBeenNthCalledWith(1, '/tags/tag-1/assign-activities?defer_activity_file_refresh=true', {
      method: 'POST',
      body: { activity_ids: ['act-1'] },
    })
    expect(apiClientMock).toHaveBeenNthCalledWith(2, '/tags/tag-2/activities?defer_activity_file_refresh=true', {
      method: 'DELETE',
      body: { activity_ids: ['act-1'] },
    })
  })

  it('fetches tag delete impact and merge preview counts and preserves merge conflict rules', async () => {
    apiClientMock.mockResolvedValueOnce({
      activity_assignments: 3,
      has_zone: true,
      route_links: 2,
      removal_history: 1,
      automation_rule_refs: 4,
    })
    const impact = await getTagDeleteImpact('tag-1')
    expect(apiClientMock).toHaveBeenLastCalledWith('/tags/tag-1/delete-impact')
    expect(impact.automation_rule_refs).toBe(4)

    apiClientMock.mockResolvedValueOnce({
      activity_assignments: 5,
      transferable_assignments: 2,
      already_present_assignments: 1,
      discarded_assignments: 2,
      route_links: 1,
      source_has_zone: true,
      target_has_zone: false,
      affected_rules: [{ id: 'rule-1', name: 'Rule 1' }],
    })
    const preview = await getTagMergePreview('target-1', 'source-1')
    expect(apiClientMock).toHaveBeenLastCalledWith('/tags/target-1/merge-preview?source_tag_id=source-1')
    expect(preview.transferable_assignments).toBe(2)
    expect(preview.already_present_assignments).toBe(1)
    expect(preview.discarded_assignments).toBe(2)
    expect(preview.affected_rules).toEqual([{ id: 'rule-1', name: 'Rule 1' }])

    const conflict = {
      status: 'conflict',
      reason: 'rule_conflict',
      conflicting_rules: [{ id: 'rule-2', name: 'Conflict rule', reason: 'field_trigger' }],
    }
    apiClientMock.mockResolvedValueOnce(conflict)
    const mergeRes = await mergeTags('target-1', 'source-1')
    expect(mergeRes).toEqual(conflict)
  })
})
