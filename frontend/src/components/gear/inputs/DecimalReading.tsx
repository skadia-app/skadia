import { useTranslation } from 'react-i18next'
import { ambiguousDecimal, parseDecimal } from '@/lib/decimalInput'
import { fmtNumber } from '@/lib/format'

/**
 * Echoes how a decimal field reads text that could also be a thousands
 * separator, e.g. "1,234" in English, so a wrong value is caught before the preview.
 */
export function DecimalReading({ text }: { text: string | undefined }) {
  const { t, i18n } = useTranslation()
  if (!ambiguousDecimal(text, i18n.language)) return null
  const value = fmtNumber(parseDecimal(text), { maximumFractionDigits: 20 }, i18n.language)
  return (
    <span role="status" className="block text-xs font-normal text-amber-700 dark:text-amber-300">
      {t('workshop.editor.decimalReading', { value })}
    </span>
  )
}
