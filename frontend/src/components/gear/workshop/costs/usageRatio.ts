import { useTranslation } from 'react-i18next'
import { costPerDistance } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatRatio } from './ledgerCommands'

/** Label and value of a cost ratio. Distances always refer to 100 km or 100 mi, so ratios compare at a glance. */
export function useUsageRatio() {
  const { t, i18n } = useTranslation()
  const { options } = useUnitFormatters()
  return (key: 'perKm' | 'perMovingHour', amount: string | null | undefined, currency: string | undefined) => {
    const value = amount ? Number(amount) : undefined
    if (key === 'perMovingHour')
      return { label: t('workshop.costs.ratios.perMovingHour'), text: formatRatio(value, currency, i18n.language) }
    const { cost, distance } = costPerDistance(value, options.units)
    return {
      label: t('workshop.costs.ratios.perDistance', { distance }),
      text: formatRatio(cost, currency, i18n.language),
    }
  }
}
