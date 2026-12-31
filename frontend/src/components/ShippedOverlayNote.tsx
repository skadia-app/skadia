import { useTranslation } from 'react-i18next'
import { formatSpeed } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

const METRES_PER_SECOND_PER_KNOT = 1852 / 3600

/** What a shipped overlay shows and what it cannot tell. */
export default function ShippedOverlayNote({ text }: { text: string }) {
  const { t } = useTranslation()
  const { options } = useUnitFormatters()
  const speed = (knots: number) => formatSpeed(knots * METRES_PER_SECOND_PER_KNOT, options, 0)
  // The parts of a wind symbol stand for these speeds.
  return <p className="pb-1">{t(text, { half: speed(5), full: speed(10), triangle: speed(50) })}</p>
}
