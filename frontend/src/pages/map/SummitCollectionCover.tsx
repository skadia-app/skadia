import { useTranslation } from 'react-i18next'
import SummitMapFullscreen from '@/components/summit/SummitMapFullscreen'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import type { Camera } from './compare/comparison'

// Closer than this, a summit is rarely in view.
const MAX_INITIAL_ZOOM = 12

interface Props {
  camera: Camera
  baseLayer: string
  close: () => void
}

/** The summit collection over the whole page, header included, at the section of the map it was opened from. */
export function SummitCollectionCover({ camera, baseLayer, close }: Props) {
  const { t } = useTranslation()
  // Takes Escape before the summit map, which would otherwise close a second time.
  const { panelRef, handleFocus, handleKeyDown } = useDialogFocus(close)
  return (
    <div
      ref={panelRef}
      role="dialog"
      aria-modal="true"
      aria-label={t('summitCollection.title')}
      tabIndex={-1}
      onFocus={handleFocus}
      onKeyDown={handleKeyDown}
      className="fixed inset-0 z-50 outline-none"
    >
      <SummitMapFullscreen
        initialCamera={{ ...camera, zoom: Math.min(camera.zoom, MAX_INITIAL_ZOOM) }}
        baseLayer={baseLayer}
        onClose={close}
      />
    </div>
  )
}
