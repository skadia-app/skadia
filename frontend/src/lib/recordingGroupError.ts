import type { TFunction } from 'i18next'
import { ApiError } from '@/api/client'

interface ErrorText {
  title: string
  message?: string
}

/**
 * Explains why a recording group could not be changed, by the code the API
 * sends. `fallback` is the text for every other failure.
 */
export function recordingGroupErrorText(err: unknown, t: TFunction, fallback: ErrorText): ErrorText {
  const code = err instanceof ApiError ? err.json?.code : undefined
  if (code === 'fusion_busy') {
    return {
      title: t('fusionGroupContext.toasts.fusionInProgressTitle'),
      message: t('fusionGroupContext.toasts.fusionInProgressMessage'),
    }
  }
  return fallback
}
