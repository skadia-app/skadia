import type { SVGProps } from 'react'

interface LogoPath {
  opacity?: number
  d: string
}

const FOLDED_PROFILE_PATHS: readonly LogoPath[] = [
  { opacity: 0.7, d: 'M3 11 22 5V29L19 26 3 42ZM3 51 19 35 22 38V53L3 59Z' },
  { d: 'M22 5 42 11V18.2L28 35 22 29ZM22 38 28 44 42 27.2V59L22 53Z' },
  { opacity: 0.82, d: 'M42 11 61 5V35L43 17 42 18.2ZM42 27.2 43 26 61 44V53L42 59Z' },
]

const FOLDED_MAP_PATHS: readonly LogoPath[] = [
  { opacity: 0.68, d: 'M 5.0 39.0 V 13.5 L 22.0 7.5 V 31.5 L 17.5 25.0 Z' },
  { opacity: 0.95, d: 'M 22.0 31.5 V 7.5 L 42.0 13.5 V 22.8 L 36.0 16.5 Z' },
  { opacity: 0.68, d: 'M 42.0 22.8 V 13.5 L 59.0 7.5 V 40.0 Z' },
  { opacity: 0.48, d: 'M 5.0 45.5 L 17.5 31.5 L 24.5 39.3 L 15.5 52.8 L 5.0 56.5 Z' },
  { opacity: 0.78, d: 'M 15.5 52.8 L 35.0 23.5 C 32.5 32.0 30.8 40.5 24.5 51.25 L 22.0 50.5 L 15.5 52.8 Z' },
  { d: 'M 37.2 24.0 L 59.0 46.2 V 50.5 L 42.0 56.5 L 35.5 54.55 C 40.5 44.5 40.2 34.0 37.2 24.0 Z' },
]

export type SkadiaLogoVariant = 'folded-profile' | 'folded-map'

const LOGO_VARIANTS: Record<SkadiaLogoVariant, readonly LogoPath[]> = {
  'folded-profile': FOLDED_PROFILE_PATHS,
  'folded-map': FOLDED_MAP_PATHS,
}

export const ACTIVE_LOGO_VARIANT: SkadiaLogoVariant = 'folded-profile'

const HEX_COLOR_RE = /^#[0-9a-f]{6}$/i

export interface SkadiaLogoProps extends Omit<SVGProps<SVGSVGElement>, 'viewBox' | 'fill'> {
  label?: string
  variant?: SkadiaLogoVariant
}

export function SkadiaLogo({ label, variant = ACTIVE_LOGO_VARIANT, className, ...props }: SkadiaLogoProps) {
  const paths = LOGO_VARIANTS[variant]
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 64 64"
      fill="currentColor"
      className={className}
      role={label ? 'img' : undefined}
      aria-label={label}
      aria-hidden={label ? undefined : true}
      {...props}
    >
      {paths.map(p => (
        <path key={p.d} opacity={p.opacity} d={p.d} />
      ))}
    </svg>
  )
}

export function SkadiaAuthHeader({ subtitle, variant }: { subtitle?: string; variant?: SkadiaLogoVariant }) {
  return (
    <div className="flex flex-col items-center text-center space-y-2.5">
      <div className="inline-flex items-center justify-center gap-2.5">
        <SkadiaLogo variant={variant} className="size-9 text-accent-DEFAULT shrink-0" />
        <h1 className="text-3xl font-extrabold text-neutral-900 dark:text-neutral-100 tracking-tight leading-none">
          skadia
        </h1>
      </div>
      {subtitle && <p className="text-sm text-neutral-500 dark:text-neutral-400">{subtitle}</p>}
    </div>
  )
}

export function buildSkadiaFaviconDataUrl(
  color: string,
  darkColor?: string,
  variant: SkadiaLogoVariant = ACTIVE_LOGO_VARIANT,
): string {
  const safeColor = HEX_COLOR_RE.test(color) ? color : '#F97316'
  const safeDarkColor = darkColor && HEX_COLOR_RE.test(darkColor) ? darkColor : undefined
  const paths = LOGO_VARIANTS[variant]
    .map(p => (p.opacity === undefined ? `<path d="${p.d}"/>` : `<path opacity="${p.opacity}" d="${p.d}"/>`))
    .join('')
  const svg =
    safeDarkColor && safeDarkColor.toLowerCase() !== safeColor.toLowerCase()
      ? `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" fill="currentColor"><style>svg{color:${safeColor}}@media(prefers-color-scheme:dark){svg{color:${safeDarkColor}}}</style>${paths}</svg>`
      : `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" fill="${safeColor}">${paths}</svg>`
  return `data:image/svg+xml,${encodeURIComponent(svg)}`
}
