import { useTranslation } from 'react-i18next'
import type { OverlayStatus } from '@/lib/vectorOverlay'

/** Below an overlay with an external style in the layer list: why it is not shown, and on demand what is missing. */
export default function OverlayStatusNote({
  status,
  details,
}: {
  status: OverlayStatus | undefined
  /** Also names the parts of the style that are not shown. */
  details: boolean
}) {
  const { t, i18n } = useTranslation()
  if (!status) return null
  const { loading, problem, missing, otherLayers } = status
  const parts = missing.map(part => t(`map.layers.overlay.parts.${part}`))
  if (otherLayers > 0) parts.push(t('map.layers.overlay.parts.other', { count: otherLayers }))
  const list = new Intl.ListFormat(i18n.language, { style: 'long', type: 'conjunction' }).format(parts)
  return (
    <div role="status" className="ml-9 mr-2 text-[11px] text-neutral-500 dark:text-neutral-400">
      {loading && <p className="pb-1">{t('map.layers.overlay.loading')}</p>}
      {!loading && problem && (
        <p className="pb-1 text-amber-700 dark:text-amber-300">{t(`map.layers.overlay.problems.${problem}`)}</p>
      )}
      {details && parts.length > 0 && <p className="pb-1">{t('map.layers.overlay.missing', { parts: list })}</p>}
    </div>
  )
}
