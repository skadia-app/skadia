import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { profileConfigForEntry, usePlannerProfileChoices } from '@/components/route-planner/usePlannerProfileChoices'
import { DEFAULT_ROUTING_PROFILE, readStoredProfile } from '@/hooks/routePlanner/profileNames'
import { INITIAL_STATE } from '@/hooks/routePlanner/state'
import type { useRoutePlanner } from '@/hooks/useRoutePlanner'
import { deepEqual } from '@/lib/deepEqual'
import { routingValues } from '@/lib/routingProfiles'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { PROFILE_LABELS, PROFILE_ORDER } from '@/lib/profileLabels'
import type { WayProfile } from './types'

type Choice = { id: string; profile: WayProfile; label: string }

interface PickerState {
  choices: Choice[]
  selected: WayProfile | null
  available: boolean
  pending: boolean
}

type Catalog = ReturnType<typeof usePlannerProfileChoices>
function profileChoices(
  t: ReturnType<typeof useTranslation>['t'],
  badRouter: boolean,
  brouter: boolean,
  customBadRouterProfiles: Catalog['customBadRouterProfiles'],
  brouterOptions: Catalog['brouterOptions'],
  isUsable: (profile: WayProfile) => boolean,
) {
  const choices: Choice[] = []
  if (badRouter) {
    for (const profile of PROFILE_ORDER) {
      choices.push({
        id: `badrouter:${profile}`,
        profile: { engine: 'badrouter', config: { profile } },
        label: t(PROFILE_LABELS[profile].labelKey),
      })
    }
    for (const entry of customBadRouterProfiles) {
      const profile = { engine: 'badrouter', config: routingValues(profileConfigForEntry(entry)) } as const
      if (isUsable(profile)) choices.push({ id: `custom:${entry.id}`, profile, label: entry.name })
    }
  }
  if (brouter) {
    for (const option of brouterOptions) {
      choices.push({
        id: `brouter:${option.value}`,
        profile: { engine: 'brouter', name: option.value },
        label: option.label,
      })
    }
  }

  return choices
}

function defaultChoice(choices: Choice[], stored: string) {
  const freshBadRouter = choices.find(choice => choice.id === `badrouter:${stored}`)?.profile
  const hiking =
    choices.find(choice => choice.id === `badrouter:${DEFAULT_ROUTING_PROFILE}`)?.profile ??
    choices.find(choice => choice.id === `brouter:${INITIAL_STATE.brouterProfile}`)?.profile
  return freshBadRouter ?? hiking ?? choices[0]?.profile ?? null
}

export function useWayChoices(planner: ReturnType<typeof useRoutePlanner>, active: boolean, chosen: WayProfile | null) {
  const { t } = useTranslation()
  const badRouter = featureAvailable(planner.capabilities, 'badrouter')
  const brouter = featureAvailable(planner.capabilities, 'brouter')
  const { customBadRouterProfiles, brouterOptions, isPending } = usePlannerProfileChoices(badRouter || brouter)
  const namedPending = brouter && isPending
  const namedReady = brouter && !isPending
  const engine = active ? planner.routingEngine : INITIAL_STATE.routingEngine
  const name = active ? planner.brouterProfile : INITIAL_STATE.brouterProfile
  const config = planner.profile.config
  const stored = readStoredProfile()
  const activeProfile = useMemo<WayProfile>(
    () =>
      engine === 'brouter'
        ? { engine, name }
        : { engine, config: active ? structuredClone(routingValues(config)) : { profile: stored } },
    [active, config, engine, name, stored],
  )

  function isUsable(profile: WayProfile): boolean {
    return profile.engine === 'badrouter'
      ? badRouter && PROFILE_ORDER.some(key => key === profile.config.profile)
      : namedReady && brouterOptions.some(option => option.value === profile.name)
  }

  const choices = profileChoices(t, badRouter, namedReady, customBadRouterProfiles, brouterOptions, isUsable)
  // Wait for the named catalog when the planner prefers it or it is the only service.
  const initialPending = namedPending && (engine === 'brouter' || !badRouter)
  const initial = isUsable(activeProfile) ? activeProfile : initialPending ? null : defaultChoice(choices, stored)
  const selected = chosen ?? initial
  const available = selected !== null && isUsable(selected)
  const pending = planner.capabilitiesPending || (chosen ? chosen.engine === 'brouter' && namedPending : initialPending)
  return { initial, available, pickerProps: { choices, selected, available, pending } }
}

export function WayPicker({
  choices,
  selected,
  available,
  pending,
  onChange,
}: PickerState & { onChange: (profile: WayProfile) => void }) {
  const { t } = useTranslation()
  const serviceLabel = (profile: WayProfile) =>
    t(
      profile.engine === 'badrouter'
        ? 'geodata.features.routing_badrouter.short'
        : 'geodata.features.routing_brouter.short',
    )
  const optionLabel = (profile: WayProfile, label: string) =>
    t('map.ruler.picker.option', {
      service: serviceLabel(profile),
      profile: label,
    })

  const selectedChoice = available && choices.find(choice => deepEqual(choice.profile, selected))
  let selectedLabel = t(pending ? 'common.loading' : 'map.ruler.picker.noProfile')
  if (selected && !selectedChoice) {
    const profileName = selected.engine === 'brouter' ? selected.name : selected.config.profile
    const preset = selected.engine === 'badrouter' && PROFILE_ORDER.find(key => key === profileName)
    const profile = optionLabel(selected, preset ? t(PROFILE_LABELS[preset].labelKey) : profileName)
    const key = available ? 'map.ruler.picker.adjusted' : 'map.ruler.picker.unavailable'
    selectedLabel = pending ? profile : t(key, { profile })
  }

  return (
    <label className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-xs font-medium text-neutral-700 dark:text-neutral-300">
      <span>{t('routePlanner.panel.profile')}</span>
      <select
        className="min-h-11 min-w-0 max-w-full grow basis-40 rounded-md border border-neutral-200 bg-white px-2 text-base focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50 sm:min-h-8 sm:text-xs dark:border-neutral-700 dark:bg-neutral-800"
        value={selectedChoice ? selectedChoice.id : ''}
        disabled={choices.length === 0}
        onChange={event => {
          const choice = choices.find(option => option.id === event.target.value)
          if (choice) onChange(structuredClone(choice.profile))
        }}
      >
        {!selectedChoice && (
          <option value="" disabled>
            {selectedLabel}
          </option>
        )}
        {choices.map(({ id, profile, label }) => (
          <option key={id} value={id}>
            {optionLabel(profile, label)}
          </option>
        ))}
      </select>
    </label>
  )
}
