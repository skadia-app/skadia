import type { TFunction } from 'i18next'
import type { LLMTestResult } from '@/api/llmSettings'
import { isEncryptionMissing } from '@/lib/encryptionMissing'

export type SaveFeedback = { saved: true; warning?: string } | { saved: false; error: string; conflict: boolean }

export function assessmentWriteError(err: unknown, t: TFunction) {
  return t(
    (err as { status?: number } | null)?.status === 409
      ? 'llmSettings.run.config_changed'
      : 'llmSettings.run.storage_error',
  )
}

export function mutationErrorMessage(err: unknown, t: TFunction): string {
  if (isEncryptionMissing(err)) return t('common.encryptionNotConfigured')
  if (err && typeof err === 'object') {
    if ((err as { status?: number }).status === 409) return t('llmSettings.run.config_changed')
    const json = (err as { json?: Record<string, unknown> }).json
    const jsonMessage = json?.message
    if (typeof jsonMessage === 'string' && jsonMessage.trim()) return jsonMessage
    const jsonDetail = json?.detail
    if (typeof jsonDetail === 'string' && jsonDetail.trim()) return jsonDetail
    const status = (err as { status?: number }).status
    const body = (err as { body?: string }).body
    if (status === 500 && typeof body === 'string' && body.trim() === '') {
      return t('llmSettings.errors.emptyProxyResponse')
    }
  }
  if (err instanceof Error && err.message.trim()) return err.message
  return t('common.unknownError')
}

export function llmTestMessage(result: LLMTestResult, t: TFunction): string {
  const detail = result.message.trim()
  switch (result.message_code) {
    case 'api_reachable':
      return t('llmSettings.connectionTest.messages.apiReachable', { detail })
    case 'api_responded_with_status':
      return t('llmSettings.connectionTest.messages.apiRespondedWithStatus', { detail })
    case 'redirect_not_followed':
      return t('llmSettings.connectionTest.messages.redirectNotFollowed', { detail })
    case 'connection_failed':
      return detail
        ? t('llmSettings.connectionTest.messages.connectionFailedWithDetail', { detail })
        : t('llmSettings.connectionTest.messages.connectionFailed')
    case 'invalid_url':
      return detail
        ? t('llmSettings.connectionTest.messages.invalidUrlWithDetail', { detail })
        : t('llmSettings.connectionTest.messages.invalidUrl')
    case 'unknown_backend_type':
      return t('llmSettings.connectionTest.messages.unknownBackendType')
    default:
      return detail
  }
}

export function llmTestWarning(result: LLMTestResult, t: TFunction): string | null {
  switch (result.warning_code) {
    case 'localhost_rewritten_for_container':
      return t('llmSettings.connectionTest.warnings.localhostRewrittenForContainer')
    default:
      return result.warning?.trim() || null
  }
}
