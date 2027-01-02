import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchAllProfiles, type RoutingProfileEntry } from '@/api/routingProfiles'
import type { ProfileConfig } from '@/lib/routingProfiles'

export const ROUTING_PROFILES_QUERY_KEY = ['routing-profiles'] as const

// Offline fallback for BRouter profiles (used when API is not available)
const BROUTER_PROFILES_FALLBACK: { value: string; labelKey: string }[] = [
  { value: 'hiking-mountain', labelKey: 'routePlanner.metadata.brouterProfiles.hikingMountain' },
  { value: 'fastbike', labelKey: 'routePlanner.metadata.brouterProfiles.fastbike' },
  { value: 'mtb', labelKey: 'routePlanner.metadata.brouterProfiles.mtb' },
  { value: 'gravel', labelKey: 'routePlanner.metadata.brouterProfiles.gravel' },
  { value: 'trekking', labelKey: 'routePlanner.panel.brouterProfiles.trekkingBike' },
  { value: 'shortest', labelKey: 'routePlanner.metadata.brouterProfiles.shortest' },
]

export function systemProfileFor(profiles: RoutingProfileEntry[], key: string | undefined) {
  return profiles.find(p => p.source === 'system' && p.base_profile === key)
}

export function profileConfigForEntry(entry: RoutingProfileEntry): ProfileConfig {
  return {
    ...entry.config,
    profile: entry.base_profile,
    ...(entry.source !== 'system' && { profile_id: entry.id }),
    ...(entry.predicates?.length && { predicates: entry.predicates }),
    ...(entry.modifier_filters && { modifier_filters: entry.modifier_filters }),
  }
}

export function usePlannerProfileChoices(enabled = true) {
  const { t } = useTranslation()
  const catalog = useQuery({
    queryKey: ROUTING_PROFILES_QUERY_KEY,
    queryFn: fetchAllProfiles,
    staleTime: 5 * 60 * 1000,
    enabled,
  })
  const badRouterProfiles = catalog.data?.profiles.filter(p => p.engine === 'badrouter') ?? []
  const customBadRouterProfiles = badRouterProfiles.filter(p => p.editable || p.source === 'filesystem')
  const reportedBrouterOptions =
    catalog.data?.profiles.filter(p => p.engine === 'brouter').map(p => ({ value: p.name, label: p.name })) ?? []
  const brouterOptions = reportedBrouterOptions.length
    ? reportedBrouterOptions
    : BROUTER_PROFILES_FALLBACK.map(p => ({ value: p.value, label: t(p.labelKey) }))

  return {
    badRouterProfiles,
    customBadRouterProfiles,
    brouterOptions,
    isPending: catalog.isPending,
  }
}
