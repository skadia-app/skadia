import { type ComponentType, gearSchema } from '@/lib/generatedGearSchema'
import { cn } from '@/lib/utils'
import { partArt } from './partArt'
import { isPartIconKey, neutralPartIcon, type PartIconKey, partIcons } from './partIcons'
import { componentTypeMap } from '@/lib/gearSchemaHelpers'

type IconType = Pick<ComponentType, 'parentKey' | 'workshop'>
type IconTypes = ReadonlyMap<string, IconType>

const systemTypes: IconTypes = componentTypeMap(gearSchema)

export function resolvePartIcon(typeKey?: string | null, types?: IconTypes): PartIconKey | undefined {
  const visited = new Set<string>()
  let key = typeKey
  while (key && !visited.has(key)) {
    visited.add(key)
    const type = types?.get(key) ?? systemTypes.get(key)
    const icon = type?.workshop?.icon
    if (isPartIconKey(icon)) return icon
    key = type?.parentKey
  }
  return undefined
}

interface PartIconProps {
  typeKey?: string | null
  types?: IconTypes
  icon?: string | null
  size?: number
  className?: string
  /** Uses the larger two-tone drawing where the type has one. */
  illustrated?: boolean
}

export function PartIcon({ typeKey, types, icon, size = 20, className, illustrated }: PartIconProps) {
  const key = isPartIconKey(icon) ? icon : resolvePartIcon(typeKey, types)
  const art = illustrated && key ? partArt[key] : undefined

  if (illustrated)
    return (
      <span
        className={cn(
          'inline-flex items-center justify-center text-neutral-800 [--paper:#fff] dark:text-neutral-200 dark:[--paper:var(--color-neutral-900)]',
          className,
        )}
        style={{ width: size, height: size }}
        aria-hidden="true"
      >
        {art ? (
          <svg
            focusable="false"
            className="size-full"
            viewBox="-1 -1 38 38"
            fill="none"
            stroke="currentColor"
            strokeWidth={1.75}
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            {art}
          </svg>
        ) : (
          <PartIcon icon={key} size={Math.round(size * 0.85)} />
        )}
      </span>
    )

  return (
    <svg
      aria-hidden="true"
      focusable="false"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.65}
      strokeLinecap="round"
      strokeLinejoin="round"
      className={className}
    >
      {key ? partIcons[key] : neutralPartIcon}
    </svg>
  )
}
