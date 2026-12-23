import { useTranslation } from 'react-i18next'
import { useModal } from '@/lib/modal'
import { isPublishPrivacyConfirmationError } from '@/lib/segmentPrivacyConfirmation'

/**
 * Returns a function for failed requests that show a segment to more people. If
 * the server refused because of a privacy zone, it asks the user, runs
 * `onConfirm` after a yes and returns true.
 */
export function useZoneConfirmation() {
  const { t } = useTranslation()
  const { openModal } = useModal()

  return (error: unknown, onConfirm: () => void): boolean => {
    if (!isPublishPrivacyConfirmationError(error)) return false
    openModal({
      title: t('segmentDetail.modals.privacyTitle'),
      message: t('segmentDetail.modals.privacyMessage'),
      buttons: [
        { label: t('common.cancel'), variant: 'default', onClick: () => {} },
        { label: t('segmentDetail.modals.showAnyway'), variant: 'destructive', onClick: onConfirm },
      ],
    })
    return true
  }
}
