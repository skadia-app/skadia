import { AccountSportColorsProvider } from '@/lib/globalSportSettings'
import { createContext, useContext, useEffect } from 'react'
import { Outlet } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { getMe, updateMe, type MeData } from '@/api/auth'
import { i18n, setLanguagePreference } from '@/i18n/i18n'
import type { SupportedLanguage } from '@/i18n/languages'
import type { UnitSystem } from '@/lib/units'
import { dayIn } from '@/lib/accountDay'
import { useAuthSessionRevision } from '@/lib/authSession'
import { invalidateGearReads } from '@/lib/queryKeys'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'

interface UserContextType {
  user: MeData | undefined
  locale: SupportedLanguage
  units: UnitSystem
  timezone: string
  setLocale: (locale: SupportedLanguage) => Promise<void>
  setUnits: (units: UnitSystem) => Promise<void>
  /** Currency offered for new amounts; an empty code removes it. */
  setCurrency: (code: string) => Promise<void>
  setTimezone: (timezone: string) => Promise<void>
  isAdmin: boolean
  isVerified: boolean
  hasPassword: boolean
  mustChangePassword: boolean
}

const UserContext = createContext<UserContextType | null>(null)

export function UserProvider({ children }: { children: React.ReactNode }) {
  const session = useAuthSessionRevision()
  return <SessionUserProvider key={session}>{children}</SessionUserProvider>
}

function SessionUserProvider({ children }: { children: React.ReactNode }) {
  const queryClient = useQueryClient()
  const { data: user, isLoading } = useQuery({
    queryKey: ['me'],
    queryFn: getMe,
    staleTime: 5 * 60 * 1000,
    retry: false,
  })

  const preferenceMutation = useMutation({
    mutationFn: updateMe,
    onSuccess: updatedUser => {
      queryClient.setQueryData(['me'], updatedUser)
    },
  })

  // The profile locale wins over a language picked on the public pages before login.
  useEffect(() => {
    if (user?.locale) void setLanguagePreference(user.locale)
  }, [user?.locale])

  if (isLoading) {
    return (
      <div className="flex items-center justify-center h-screen">
        <div className="animate-spin h-8 w-8 border-2 border-accent-DEFAULT border-t-transparent rounded-full" />
      </div>
    )
  }

  const locale = user?.locale ?? FALLBACK_LANGUAGE
  const units = user?.units ?? 'metric'
  const timezone = user?.timezone || 'UTC'

  return (
    <UserContext.Provider
      key={user?.user_id ?? ANONYMOUS_USER_ID}
      value={{
        user,
        locale,
        units,
        timezone,
        setLocale: async nextLocale => {
          // A profile save can succeed even when the catalog download fails.
          if (nextLocale === user?.locale) {
            if (i18n.language !== nextLocale) void setLanguagePreference(nextLocale)
            return
          }
          await preferenceMutation.mutateAsync({ locale: nextLocale })
        },
        setUnits: async nextUnits => {
          await preferenceMutation.mutateAsync({ units: nextUnits })
        },
        setCurrency: async code => {
          await preferenceMutation.mutateAsync({ currency: code })
          // Equipment without recorded amounts takes over the currency.
          invalidateGearReads(queryClient)
        },
        setTimezone: async nextTimezone => {
          await preferenceMutation.mutateAsync({ timezone: nextTimezone })
          // Any answer that depends on calendar days may be stale. The moved
          // training load follows with the background job, whose end
          // refreshes its readers again (useActiveJobTransitions).
          void queryClient.invalidateQueries({ predicate: query => query.queryKey[0] !== 'me' })
        },
        isAdmin: user?.is_admin ?? false,
        isVerified: user?.email_verified ?? false,
        hasPassword: user?.has_password ?? false,
        mustChangePassword: user?.must_change_password ?? false,
      }}
    >
      {children}
    </UserContext.Provider>
  )
}

/** Layout-route wrapper: provides UserContext to all child routes via Outlet. */
export function UserProviderLayout() {
  return (
    <UserProvider>
      <AccountRoutes />
    </UserProvider>
  )
}

function AccountRoutes() {
  const { user, mustChangePassword } = useUser()
  return (
    <AccountSportColorsProvider userId={mustChangePassword ? undefined : user?.user_id}>
      <Outlet />
    </AccountSportColorsProvider>
  )
}

export function useUser() {
  const ctx = useContext(UserContext)
  if (!ctx) throw new Error('useUser must be used within UserProvider')
  return ctx
}

/** Stands in for the user id while no user is known. */
export const ANONYMOUS_USER_ID = 'anon'

/**
 * Returns the current user's id, or `'anon'` when no UserProvider is mounted
 * (tests, public pages) or the profile could not be loaded. UserProvider
 * renders its children only after the first profile request has finished.
 * Stable accessor for React-Query keys that need to be user-scoped as
 * defense-in-depth against cross-user cache leakage.
 *
 * The value is included in query-key tuples (e.g. `['user-map-layers', userId]`)
 * so cache reads from a stale user-id never collide with the new user's data,
 * even if `queryClient.clear()` somehow doesn't run on logout.
 */
export function useCurrentUserId(): string {
  const ctx = useContext(UserContext)
  return ctx?.user?.user_id ?? ANONYMOUS_USER_ID
}

/** Currency the account sets for new amounts, or undefined when the user chooses each time. */
export function useAccountCurrency(): string | undefined {
  return useContext(UserContext)?.user?.currency ?? undefined
}

/**
 * The current calendar day of the account, `YYYY-MM-DD`. The API counts days in
 * the zone of the account, which can differ from the browser's. Without a
 * UserProvider the browser's zone applies.
 */
export function useAccountToday(): string {
  return dayIn(new Date(), useContext(UserContext)?.timezone)
}
