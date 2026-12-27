import { describe, expect, it, vi } from 'vitest'

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: apiClientMock,
}))

import { setGroupSportType } from '@/api/recordingGroups'

describe('recording group API', () => {
  it('keeps virtual status local when setting a group sport from a recording', async () => {
    apiClientMock.mockResolvedValueOnce(undefined)

    const member = {
      sport_type: 'cycling',
      sub_type: 'mountain',
      is_electric: true,
      is_indoor: false,
      is_virtual: true,
    }
    await setGroupSportType('group-1', member)

    expect(apiClientMock).toHaveBeenCalledWith('/recording-groups/group-1/sport-type', {
      method: 'PATCH',
      body: {
        sport_type: 'cycling',
        sub_type: 'mountain',
        is_electric: true,
        is_indoor: false,
      },
    })
  })
})
