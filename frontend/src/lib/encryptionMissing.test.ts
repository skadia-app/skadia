import { describe, expect, it } from 'vitest'
import { ApiError } from '@/api/client'
import { mutationErrorMessage } from '@/pages/llm-settings/llmFeedback'
import { isEncryptionMissing } from './encryptionMissing'

describe('isEncryptionMissing', () => {
  it('recognizes the code of the server only', () => {
    const missing = new ApiError(500, '', { code: 'encryption_not_configured', detail: 'synthetic' })
    expect(isEncryptionMissing(missing)).toBe(true)
    expect(isEncryptionMissing(new ApiError(500, '', { detail: 'encryption_not_configured' }))).toBe(false)
    expect(isEncryptionMissing(new Error('encryption_not_configured'))).toBe(false)
    expect(mutationErrorMessage(missing, ((key: string) => key) as never)).toBe('common.encryptionNotConfigured')
  })
})
