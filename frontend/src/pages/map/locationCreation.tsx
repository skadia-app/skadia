import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'

/** Why a location tag was not created; 'uncertain' means it may exist nevertheless. */
export type CreationError = 'conflict' | 'failed' | 'uncertain'

export function creationError(error: unknown): CreationError {
  if (!(error instanceof ApiError)) return 'uncertain'
  return error.status === 409 ? 'conflict' : 'failed'
}

/** A location tag can also exist without the activities that were meant to get it. */
export type LocationSaveError = CreationError | 'unassigned'

export function saveErrorText(t: TFunction, error: LocationSaveError, count?: number): string {
  switch (error) {
    case 'conflict':
      return t('map.locationMenu.tagConflict')
    case 'unassigned':
      return t('map.locationMenu.tagUnassigned', { count })
    case 'uncertain':
      return t('map.locationMenu.tagUncertain')
    case 'failed':
      return t('map.locationMenu.tagError')
  }
}

/** A name conflict belongs to the name field, everything else is said here. */
export function CreationErrorNote({ error, count }: { error: LocationSaveError | null; count?: number }) {
  const { t } = useTranslation()
  if (!error || error === 'conflict') return null
  return (
    <p role="alert" className="text-sm text-red-600 dark:text-red-400">
      {saveErrorText(t, error, count)}
    </p>
  )
}
