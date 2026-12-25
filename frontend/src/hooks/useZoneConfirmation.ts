import { useTranslation } from 'react-i18next'
import { useModal } from '@/lib/modal'
import { isPublishPrivacyConfirmationError } from '@/lib/segmentPrivacyConfirmation'

const ZONE_MESSAGES = {
  segment: 'segmentDetail.modals.privacyMessage',
  place: 'targetObjects.placeInZone',
  region: 'targetObjects.regionInZone',
}

/**
 * Returns a function for failed requests that show something to more people. If
 * the server refused because of a privacy zone, it asks the user, runs
 * `onConfirm` after a yes and returns true.
 */
export function useZoneConfirmation() {
  const { t } = useTranslation()
  const { openModal } = useModal()

  return (error: unknown, onConfirm: () => void, kind: keyof typeof ZONE_MESSAGES = 'segment'): boolean => {
    if (!isPublishPrivacyConfirmationError(error)) return false
    openModal({
      title: t('segmentDetail.modals.privacyTitle'),
      message: t(ZONE_MESSAGES[kind]),
      buttons: [
        { label: t('common.cancel'), variant: 'default', onClick: () => {} },
        { label: t('segmentDetail.modals.showAnyway'), variant: 'destructive', onClick: onConfirm },
      ],
    })
    return true
  }
}
