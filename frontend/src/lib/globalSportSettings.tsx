import { createContext, useContext, useState, useCallback, useMemo, useEffect, type ReactNode } from 'react'
import { useMutation, useMutationState, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { apiClient } from '@/api/client'
import { SPORT_COLORS_KEY } from './queryKeys'
import { authSession } from './authSession'
import { useToast } from './toast'
import { categoryColorKey, colorsForSports, resolveSportColor, type SportColors } from './sportColors'

const HIDE_UNUSED_KEY = 'skadia-hide-unused-sports'
const ENDPOINT = '/settings/sport-colors'
const EMPTY: SportColors = {}

interface ColorPatch {
  colors: Record<string, string | null>
  reset?: boolean
}

function applyPatch(previous: SportColors, patch: ColorPatch): SportColors {
  const next = patch.reset ? {} : { ...previous }
  for (const [sport, color] of Object.entries(patch.colors)) {
    if (color === null) delete next[sport]
    else next[sport] = color
  }
  return next
}

const ColorContext = createContext<{ colors: SportColors; save: (patch: ColorPatch) => void } | null>(null)

/** Mounted inside the keyed account boundary. Old browser palettes have no known owner. */
export function AccountSportColorsProvider({ userId, children }: { userId?: string; children: ReactNode }) {
  const client = useQueryClient()
  const { addToast } = useToast()
  const { t } = useTranslation()
  const session = authSession
  const key = [...SPORT_COLORS_KEY, userId, session.revision]
  const { data = EMPTY, isError } = useQuery({
    queryKey: key,
    enabled: !!userId,
    queryFn: ({ signal }) => apiClient<SportColors>(ENDPOINT, { signal, cache: 'no-store' }),
    staleTime: 0,
  })

  useEffect(() => {
    if (isError) addToast({ type: 'error', title: t('settingsPage.sports.loadFailed'), duration: 0 })
  }, [isError, addToast, t])

  // Serialize writes and layer pending choices over the last server response.
  // A failed change drops out without undoing later edits or resending stale colors.
  const { mutate } = useMutation({
    mutationKey: key,
    // Attempt the request even when offline so it fails visibly instead of
    // leaving a choice queued in memory until the tab closes.
    networkMode: 'always',
    scope: { id: key.join(':') },
    mutationFn: (patch: ColorPatch) => {
      if (!userId || session !== authSession) throw new Error('No active account')
      return apiClient<SportColors>(ENDPOINT, { method: 'PATCH', body: patch, retryAfterRefresh: true })
    },
    onSuccess: async colors => {
      await client.cancelQueries({ queryKey: key })
      if (session === authSession) client.setQueryData(key, colors)
    },
    onError: () => {
      if (session !== authSession) return
      addToast({ type: 'error', title: t('settingsPage.sports.saveFailed'), duration: 0 })
      void client.invalidateQueries({ queryKey: key })
    },
  })
  const pending = useMutationState({
    filters: { mutationKey: key, status: 'pending' },
    select: mutation => mutation.state.variables as ColorPatch,
  })
  const colors = useMemo(() => pending.reduce(applyPatch, data), [pending, data])
  const value = useMemo(() => ({ colors, save: mutate }), [colors, mutate])
  return <ColorContext.Provider value={value}>{children}</ColorContext.Provider>
}

export function useSportPalette() {
  return useContext(ColorContext)?.colors ?? EMPTY
}

export function useSportColor() {
  const colors = useSportPalette()
  return useCallback((sport: string, fallback?: string) => resolveSportColor(colors, sport, fallback), [colors])
}

function loadHideUnused(): boolean {
  try {
    const raw = localStorage.getItem(HIDE_UNUSED_KEY)
    if (raw !== null) return raw === 'true'
  } catch {
    // Storage is optional.
  }
  return true
}

const VisibilityContext = createContext<{ hideUnused: boolean; setHideUnused: (value: boolean) => void } | null>(null)

export function GlobalSportSettingsProvider({ children }: { children: ReactNode }) {
  const [hideUnused, setHideUnusedState] = useState(loadHideUnused)
  const setHideUnused = useCallback((value: boolean) => {
    setHideUnusedState(value)
    localStorage.setItem(HIDE_UNUSED_KEY, String(value))
  }, [])
  return <VisibilityContext.Provider value={{ hideUnused, setHideUnused }}>{children}</VisibilityContext.Provider>
}

export function useGlobalSportSettings() {
  const visibility = useContext(VisibilityContext)
  const account = useContext(ColorContext)
  const getSportColor = useSportColor()
  if (!visibility) throw new Error('useGlobalSportSettings must be used within GlobalSportSettingsProvider')

  return {
    ...visibility,
    getSportColor,
    customColors: account?.colors ?? EMPTY,
    setSportColors(sports: string[], color: string | null, category?: string) {
      // Apply a category to the displayed sports in the same write. Hidden
      // exceptions survive, and future sports inherit without a backfill.
      const colors = category
        ? { ...colorsForSports(sports, null), [categoryColorKey(category)]: color }
        : colorsForSports(sports, color)
      account?.save({ colors })
    },
    resetAllColors: () => account?.save({ colors: {}, reset: true }),
  }
}
