import { cn } from '@/lib/utils'
import { normalizeCountryCode } from '@/lib/countryFlags'

const countryFlagAssets = import.meta.glob<string>('/node_modules/country-flag-icons/3x2/*.svg', {
  eager: true,
  query: '?url&no-inline',
  import: 'default',
})

interface CountryFlagProps {
  code: string | null | undefined
  label?: string
  decorative?: boolean
  className?: string
}

export default function CountryFlag({ code, label, decorative = false, className }: CountryFlagProps) {
  const normalized = normalizeCountryCode(code)
  if (!normalized) return null

  const src = countryFlagAssets[`/node_modules/country-flag-icons/3x2/${normalized.toUpperCase()}.svg`]
  if (!src) return null

  const accessible = !decorative && Boolean(label)

  return (
    <img
      src={src}
      alt={accessible ? label : ''}
      aria-hidden={accessible ? undefined : true}
      className={cn('inline-block h-[1em] w-[1.5em] shrink-0 object-contain align-[-0.1em]', className)}
    />
  )
}
