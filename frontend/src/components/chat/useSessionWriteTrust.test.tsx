import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getChatWriteTrust, setSessionWriteTrust, writeTrustErrorCode, type ChatWriteTrust } from '@/api/chat'
import { useSessionWriteTrust } from './useSessionWriteTrust'

vi.mock('@/api/chat', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/chat')>()),
  getChatWriteTrust: vi.fn(),
  setSessionWriteTrust: vi.fn(),
}))

const HASH_A = 'a'.repeat(64)
const HASH_B = 'b'.repeat(64)

function trust(overrides: Partial<ChatWriteTrust> & { granted?: boolean } = {}): ChatWriteTrust {
  const { granted = false, ...rest } = overrides
  return {
    active_model_label: 'model-a',
    active_identity_hash: HASH_A,
    level: 'ask',
    effective_level: granted ? 'auto_single' : 'ask',
    inactive_reason: null,
    max_level: 'auto_single',
    auto_all_available: false,
    session: { session_id: 'session-1', auto_confirm_single: granted, foreign_content: false },
    models: [],
    ...rest,
  }
}

function apiError(code: string) {
  return Object.assign(new Error(code), { json: { error: code } })
}

describe('useSessionWriteTrust', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('reads the state of the session it is given', async () => {
    vi.mocked(getChatWriteTrust).mockResolvedValue(trust())
    const { result } = renderHook(() => useSessionWriteTrust('session-1'))

    await waitFor(() => expect(result.current.state).toEqual(trust()))
    expect(getChatWriteTrust).toHaveBeenCalledWith('session-1')
  })

  it('skips the read for the session named by skipReadFor', async () => {
    vi.mocked(getChatWriteTrust).mockResolvedValue(trust())
    const skip = { current: 'session-1' as string | null }
    const { result } = renderHook(() => useSessionWriteTrust('session-1', skip))

    await act(async () => {})
    expect(getChatWriteTrust).not.toHaveBeenCalled()
    expect(result.current.state).toBeNull()
  })

  describe('setGrant', () => {
    it('grants with the given hash and stores the result', async () => {
      vi.mocked(getChatWriteTrust).mockResolvedValue(trust())
      vi.mocked(setSessionWriteTrust).mockResolvedValue(trust({ granted: true }))
      const { result } = renderHook(() => useSessionWriteTrust('session-1'))
      await waitFor(() => expect(result.current.state).not.toBeNull())

      await act(() => result.current.setGrant({ enabled: true, identityHash: HASH_B }))

      // The hash of the asking model wins over the one the state read.
      expect(setSessionWriteTrust).toHaveBeenCalledWith('session-1', true, HASH_B)
      expect(getChatWriteTrust).toHaveBeenCalledTimes(1)
      expect(result.current.state?.session?.auto_confirm_single).toBe(true)
    })

    it('grants without reading the state first', async () => {
      vi.mocked(setSessionWriteTrust).mockResolvedValue(trust({ granted: true }))
      const skip = { current: 'session-1' as string | null }
      const { result } = renderHook(() => useSessionWriteTrust('session-1', skip))

      await act(() => result.current.setGrant({ enabled: true, identityHash: HASH_A }))

      expect(getChatWriteTrust).not.toHaveBeenCalled()
      expect(setSessionWriteTrust).toHaveBeenCalledWith('session-1', true, HASH_A)
    })

    it('revokes without a hash', async () => {
      vi.mocked(getChatWriteTrust).mockResolvedValue(trust({ granted: true }))
      vi.mocked(setSessionWriteTrust).mockResolvedValue(trust())
      const { result } = renderHook(() => useSessionWriteTrust('session-1'))
      await waitFor(() => expect(result.current.state?.session?.auto_confirm_single).toBe(true))

      await act(() => result.current.setGrant({ enabled: false }))

      expect(setSessionWriteTrust).toHaveBeenCalledWith('session-1', false)
      expect(result.current.state?.session?.auto_confirm_single).toBe(false)
    })

    it('reloads the state and rethrows when the model changed', async () => {
      vi.mocked(getChatWriteTrust)
        .mockResolvedValueOnce(trust())
        .mockResolvedValue(trust({ active_identity_hash: HASH_B }))
      vi.mocked(setSessionWriteTrust).mockRejectedValue(apiError('chat_write_trust.model_changed'))
      const { result } = renderHook(() => useSessionWriteTrust('session-1'))
      await waitFor(() => expect(result.current.state?.active_identity_hash).toBe(HASH_A))

      let code = ''
      await act(async () => {
        await result.current.setGrant({ enabled: true, identityHash: HASH_A }).catch(err => {
          code = writeTrustErrorCode(err)
        })
      })

      expect(code).toBe('chat_write_trust.model_changed')
      expect(result.current.state?.active_identity_hash).toBe(HASH_B)
    })

    it('rethrows other errors without reloading', async () => {
      vi.mocked(getChatWriteTrust).mockResolvedValue(trust())
      vi.mocked(setSessionWriteTrust).mockRejectedValue(apiError('chat_write_trust.instance_limit'))
      const { result } = renderHook(() => useSessionWriteTrust('session-1'))
      await waitFor(() => expect(result.current.state).not.toBeNull())

      await act(async () => {
        await expect(result.current.setGrant({ enabled: true, identityHash: HASH_A })).rejects.toThrow(
          'chat_write_trust.instance_limit',
        )
      })

      expect(getChatWriteTrust).toHaveBeenCalledTimes(1)
    })
  })
})
