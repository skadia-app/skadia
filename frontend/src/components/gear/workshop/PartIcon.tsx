import { type ComponentType, gearSchema } from '@/lib/generatedGearSchema'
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
}

export function PartIcon({ typeKey, types, icon, size = 20, className }: PartIconProps) {
  const key = isPartIconKey(icon) ? icon : resolvePartIcon(typeKey, types)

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
