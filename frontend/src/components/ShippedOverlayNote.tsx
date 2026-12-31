import { useTranslation } from 'react-i18next'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { shippedOverlayNote } from '@/lib/shippedOverlays'
import { speedDisplayUnit, speedToDisplayValue } from '@/lib/units'
import { useUser } from '@/providers/UserProvider'

const METRES_PER_SECOND_PER_KNOT = 1852 / 3600

function Note({ text }: { text: string }) {
  const { t } = useTranslation()
  const { units } = useUser()
  const speed = (knots: number) =>
    `${Math.round(speedToDisplayValue(knots * METRES_PER_SECOND_PER_KNOT, units))} ${speedDisplayUnit(units)}`
  // The parts of a wind symbol stand for these speeds.
  return <p className="pb-1">{t(text, { half: speed(5), full: speed(10), triangle: speed(50) })}</p>
}

/** What a shipped overlay shows and what it cannot tell. */
export default function ShippedOverlayNote({ layer }: { layer: MapLayer | UserMapLayer }) {
  const text = shippedOverlayNote(layer)
  return text && <Note text={text} />
}
