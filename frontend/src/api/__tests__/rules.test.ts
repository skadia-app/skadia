import { beforeEach, describe, expect, it, vi } from 'vitest'

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: apiClientMock,
}))

import { applyRules, applySingleRule, dryRunAllRules, dryRunSingleRule } from '@/api/rules'

describe('rules API override_tag_removals option', () => {
  beforeEach(() => {
    apiClientMock.mockReset()
    apiClientMock.mockResolvedValue({})
  })

  it('omits override_tag_removals when false or unset', async () => {
    await applyRules()
    await applySingleRule('rule-1')
    await dryRunAllRules(0)
    await dryRunSingleRule('rule-1', true, 50)
    await applyRules({ override_tag_removals: false })
    await dryRunAllRules(0, { override_tag_removals: false })

    expect(apiClientMock).toHaveBeenNthCalledWith(1, '/automation-rules/apply', { method: 'POST' })
    expect(apiClientMock).toHaveBeenNthCalledWith(2, '/automation-rules/rule-1/apply', { method: 'POST' })
    expect(apiClientMock).toHaveBeenNthCalledWith(
      3,
      '/automation-rules/apply?dry_run=true&limit=50&offset=0&compare=true',
      { method: 'POST' },
    )
    expect(apiClientMock).toHaveBeenNthCalledWith(
      4,
      '/automation-rules/rule-1/apply?dry_run=true&limit=50&offset=50&compare=true',
      { method: 'POST' },
    )
    expect(apiClientMock).toHaveBeenNthCalledWith(5, '/automation-rules/apply', { method: 'POST' })
    expect(apiClientMock).toHaveBeenNthCalledWith(
      6,
      '/automation-rules/apply?dry_run=true&limit=50&offset=0&compare=true',
      { method: 'POST' },
    )
  })

  it('uses the same activity selection on live and preview endpoints', async () => {
    const options = { from: '2026-01-01', to: '2026-12-31', sport_type: 'cycling', override_manual_values: true }
    await applyRules(options)
    await applySingleRule('rule-1', options)
    await dryRunAllRules(50, options)
    await dryRunSingleRule('rule-1', true, 50, options)
    expect(apiClientMock).toHaveBeenCalledTimes(4)
    for (const [path] of apiClientMock.mock.calls) {
      const params = new URL(path, 'https://example.test').searchParams
      expect(Object.fromEntries(params)).toMatchObject({ ...options, override_manual_values: 'true' })
    }
  })

  it('appends override_tag_removals=true on preview and apply endpoints when enabled', async () => {
    await applyRules({ override_tag_removals: true })
    await applySingleRule('rule-1', { override_tag_removals: true })
    await dryRunAllRules(0, { override_tag_removals: true })
    await dryRunSingleRule('rule-1', true, 0, { override_tag_removals: true })

    expect(apiClientMock).toHaveBeenNthCalledWith(1, '/automation-rules/apply?override_tag_removals=true', {
      method: 'POST',
    })
    expect(apiClientMock).toHaveBeenNthCalledWith(2, '/automation-rules/rule-1/apply?override_tag_removals=true', {
      method: 'POST',
    })
    expect(apiClientMock).toHaveBeenNthCalledWith(
      3,
      '/automation-rules/apply?dry_run=true&limit=50&offset=0&compare=true&override_tag_removals=true',
      { method: 'POST' },
    )
    expect(apiClientMock).toHaveBeenNthCalledWith(
      4,
      '/automation-rules/rule-1/apply?dry_run=true&limit=50&offset=0&compare=true&override_tag_removals=true',
      { method: 'POST' },
    )
  })
})
