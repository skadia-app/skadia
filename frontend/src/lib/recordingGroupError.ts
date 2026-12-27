import type { TFunction } from 'i18next'
import { ApiError } from '@/api/client'

interface ErrorText {
  title: string
  message?: string
}

/**
 * Explains why a recording group could not be changed, by the code the API
 * sends. Some actions can also be blocked by a restore or a row lock.
 * Pass their broader explanation as `busy` and use `fallback` for other failures.
 */
export function recordingGroupErrorText(err: unknown, t: TFunction, fallback: ErrorText, busy?: ErrorText): ErrorText {
  if (!(err instanceof ApiError)) return fallback
  switch (err.json?.code) {
    case 'groups_changed':
      return { title: t('recordingCards.changed') }
    case 'fusion_busy':
      return (
        busy ?? {
          title: t('fusionGroupContext.toasts.fusionInProgressTitle'),
          message: t('fusionGroupContext.toasts.fusionInProgressMessage'),
        }
      )
    case 'multisport_leg':
      return {
        title: t('fusionGroupContext.toasts.multisportLegTitle'),
        message: t('fusionGroupContext.toasts.multisportLegMessage'),
      }
    case 'fusion_source':
      return {
        title: t('fusionGroupContext.toasts.fusionSourceTitle'),
        message: t('fusionGroupContext.toasts.fusionSourceMessage'),
      }
  }
  // The only conflict without a code.
  if (err.status === 409) {
    return {
      title: t('fusionGroupContext.toasts.alreadyInOtherGroupTitle'),
      message: t('fusionGroupContext.toasts.alreadyInOtherGroupMessage'),
    }
  }
  return fallback
}
