import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import ConfirmModal from '@/components/ConfirmModal'
import { useToast } from '@/lib/toast'

export function useHealthEntryMutation<T extends { override?: boolean }>(
  save: (input: T) => Promise<unknown>,
  onSuccess: () => void,
) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [conflict, setConflict] = useState<T | null>(null)
  const { mutate, isPending } = useMutation({
    mutationFn: (input: T) => save(input),
    onSuccess,
    onError: (err, input) => {
      if (err instanceof ApiError && err.status === 409 && !input.override) {
        setConflict(input)
        return
      }
      setConflict(null)
      addToast({ type: 'error', title: t('healthDialogs.saveFailed'), message: String(err), duration: 0 })
    },
  })

  // Retry the exact submitted values, even if the form changed during the request.
  const confirmation = conflict && (
    <ConfirmModal
      title={t('healthDialogs.conflictTitle')}
      message={t('healthDialogs.conflictMessage')}
      confirmLabel={t('healthDialogs.replaceValues')}
      confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
      isPending={isPending}
      onClose={() => {
        if (!isPending) setConflict(null)
      }}
      onConfirm={() => mutate({ ...conflict, override: true })}
    />
  )
  return { mutate, isPending, confirmation }
}
