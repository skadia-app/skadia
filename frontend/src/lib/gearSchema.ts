import { useQuery, useQueryClient } from '@tanstack/react-query'
import { API_BASE, throwOnApiResponse } from '@/api/client'
import { apiFetch, isAuthenticated } from './auth'
import { authSession, useAuthSessionRevision } from './authSession'
import {
  gearSchema as generated,
  type GearSchema,
  type Attribute,
  type GearType,
  type Condition,
  type ConditionOp,
  type RecommendedAttribute,
  type RecommendedConstraints,
  type WorkshopTemplate,
  type WorkshopSlot,
  type MeasurementDefault,
  type TaskDefault,
  type ComponentType,
  type GearTypeSlot,
  type OptionSet,
  type OptionValue,
  type PartDefaults,
} from './generatedGearSchema'

export type { GearSchema, Attribute, GearType, Condition, ConditionOp, RecommendedAttribute, RecommendedConstraints }

type AttributeDefaults = Record<string, unknown>

type EffectiveWorkshopTemplate = Omit<WorkshopTemplate, 'slots'> & {
  slots: (WorkshopSlot & {
    attributeDefaults?: AttributeDefaults
    measurements?: MeasurementDefault[]
    tasks?: TaskDefault[]
  })[]
}

export interface PersonalCatalog {
  gearTypes?: GearType[]
  componentTypes?: ComponentType[]
  templates?: EffectiveWorkshopTemplate[]
  attributes?: Attribute[]
  optionSets?: OptionSet[]
  optionValues?: Record<string, OptionValue[]>
  gearOverrides?: Record<
    string,
    { attributeKeys?: string[]; attributeDefaults?: AttributeDefaults; slots?: GearTypeSlot[] }
  >
  componentOverrides?: Record<
    string,
    { attributeKeys?: string[]; attributeDefaults?: AttributeDefaults; workshop?: PartDefaults }
  >
}

export interface EffectiveGearSchema extends GearSchema {
  templates?: EffectiveWorkshopTemplate[]
  gearAttributeDefaults?: Record<string, AttributeDefaults>
  componentAttributeDefaults?: Record<string, AttributeDefaults>
  personal?: PersonalCatalog
}

interface GearSchemaSnapshot {
  schema: EffectiveGearSchema
  etag: string | null
}

export const gearSchemaQueryKey = ['gear-schema'] as const

export function useGearSchemaQuery() {
  const revision = useAuthSessionRevision()
  const client = useQueryClient()
  const queryKey = [...gearSchemaQueryKey, revision] as const

  return useQuery({
    queryKey,
    enabled: isAuthenticated(),
    staleTime: 0,
    queryFn: async ({ signal }): Promise<GearSchemaSnapshot> => {
      if (revision !== authSession.revision) throw new DOMException('Session changed', 'AbortError')
      const cached = client.getQueryData<GearSchemaSnapshot>(queryKey)
      const response = await apiFetch(`${API_BASE}/gear/schema`, {
        cache: 'no-store',
        headers: cached?.etag ? { 'If-None-Match': cached.etag } : undefined,
        signal,
      })
      signal.throwIfAborted()
      if (revision !== authSession.revision) throw new DOMException('Session changed', 'AbortError')
      if (response.status === 304 && cached) return cached
      const schema = await throwOnApiResponse<EffectiveGearSchema>(response)
      signal.throwIfAborted()
      if (revision !== authSession.revision) throw new DOMException('Session changed', 'AbortError')
      if (!schema) throw new Error('Empty gear schema response')
      return { schema, etag: response.headers.get('ETag') }
    },
  })
}

export function useGearSchema(): EffectiveGearSchema {
  return useGearSchemaQuery().data?.schema ?? generated
}

export function getActiveSchema(): GearSchema {
  return generated
}

export function lookupGearType(key: string): GearType | undefined {
  return generated.gearTypes.find(gt => gt.key === key)
}
