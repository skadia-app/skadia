import { useTranslation } from 'react-i18next'
import ConfirmModal from '@/components/ConfirmModal'

interface DiscardLiftsDialogProps {
  /** The lifts are not detected again afterwards. */
  turnsOff?: boolean
  isPending?: boolean
  onConfirm: () => void
  onClose: () => void
}

/** The question before everything that discards the lifts of an activity together with the decisions about them. */
export default function DiscardLiftsDialog({
  turnsOff = false,
  isPending,
  onConfirm,
  onClose,
}: DiscardLiftsDialogProps) {
  const { t } = useTranslation()
  return (
    <ConfirmModal
      title={turnsOff ? t('lift.review.turnOff.title') : t('lift.review.recalculate.title')}
      message={turnsOff ? t('lift.review.turnOff.message') : t('lift.review.recalculate.message')}
      confirmLabel={turnsOff ? t('lift.review.turnOff.confirm') : t('lift.review.recalculate.confirm')}
      isPending={isPending}
      onConfirm={onConfirm}
      onClose={onClose}
    />
  )
}
