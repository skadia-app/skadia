import { useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { useWorkshopRevision } from '@/api/workshop'
import { useGearSchemaQuery } from '@/lib/gearSchema'
import { useOptionalToast } from '@/lib/toast'
import type { CatalogChange } from '../editor/OwnType'
import type { StartReview } from '../WorkshopConfirmation'
import { catalogChange } from './model'

/**
 * Sends an addition to the personal catalog on top of the saved state. A catalog change replaces the whole catalog
 * and is refused on an outdated revision, so neither the page's revision nor its copy of the catalog will do: both
 * may still lack what the user saved a moment ago.
 */
export function useCatalogAddition(start: StartReview): CatalogChange {
  const { t } = useTranslation()
  const toast = useOptionalToast()
  const currentRevision = useWorkshopRevision()
  const { refetch } = useGearSchemaQuery()
  const busy = useRef(false)
  return async (add, saved) => {
    if (busy.current) return
    busy.current = true
    try {
      // The revision comes first: a change that arrives between the two reads is then refused instead of undone.
      const revision = await currentRevision()
      const { data } = await refetch({ throwOnError: true })
      start([catalogChange(add(data?.schema.personal ?? {}))], saved, revision)
    } catch {
      toast?.addToast({ type: 'error', title: t('common.viewLoadError') })
    } finally {
      busy.current = false
    }
  }
}
