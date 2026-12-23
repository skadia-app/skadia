import { useTranslation } from 'react-i18next'
import type { MapLayerForm } from '@/lib/mapLayerForm'

/** Says in a map layer form which parts of a vector style an overlay shows. */
export default function VectorOverlayHint({
  id,
  form,
}: {
  id: string
  form: Pick<MapLayerForm, 'role' | 'source_kind'>
}) {
  const { t } = useTranslation()
  if (form.role !== 'overlay' || form.source_kind !== 'vector_style') return null
  return (
    <p id={id} className="text-xs text-neutral-500 dark:text-neutral-400">
      {t('map.layers.overlay.hint')}
    </p>
  )
}
