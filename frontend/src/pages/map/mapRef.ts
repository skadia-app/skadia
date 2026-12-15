import type * as maplibregl from '@/lib/maplibre'
import type { RefObject } from 'react'

export type MapRef = RefObject<maplibregl.Map | null>
