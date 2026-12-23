import { useId, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { assignRouteSports, listRoutes, type PlannedRoute, type RouteSportAssignment } from '@/api/routes'
import { ModalHeader } from '@/components/ui/ModalHeader'
import { ModalShell } from '@/components/ui/ModalShell'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { OPEN_SPORT_TYPE, routeSportOptions } from '@/lib/sportTaxonomy'
import { useToast } from '@/lib/toast'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

const PAGE_LIMIT = 200
const KEEP_OPEN = 'open'

const SELECT_CLASS =
  'min-w-0 rounded-lg border border-neutral-300 bg-white px-3 py-1.5 text-sm text-neutral-900 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100'

/** Assignments for all routes with a choice: the route's own one, else the shared one. */
function routeSportAssignments(
  routes: PlannedRoute[],
  shared: string,
  exceptions: Record<string, string>,
): RouteSportAssignment[] {
  return routes.flatMap(route => {
    const choice = exceptions[route.id] || shared
    if (!choice || choice === KEEP_OPEN) return []
    const [sportType, subType] = choice.split(':')
    return [{ route_id: route.id, sport_type: sportType, sub_type: subType || null }]
  })
}

/** Notice for imported routes without a sport, with the dialog that adds it. */
export function OpenSportRoutes() {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const { data } = useQuery({
    queryKey: ['routes', 'open-sport'],
    queryFn: () => listRoutes({ sport_predicates: OPEN_SPORT_TYPE, sort: 'name', limit: PAGE_LIMIT }),
    staleTime: 30_000,
  })
  if (!data || data.total === 0) return null

  return (
    <>
      <div className="mb-6 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-300 bg-amber-50 px-4 py-3 dark:border-amber-800 dark:bg-amber-950/30">
        <p className="text-sm text-neutral-800 dark:text-neutral-200">
          {t('routesPage.openSport.notice', { count: data.total })}
        </p>
        <button
          type="button"
          onClick={() => setOpen(true)}
          className="cursor-pointer rounded-lg border border-neutral-300 bg-white px-3 py-1.5 text-sm font-medium text-neutral-800 hover:bg-neutral-50 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-200 dark:hover:bg-neutral-800"
        >
          {t('routesPage.openSport.assign')}
        </button>
      </div>
      {open && <OpenSportDialog routes={data.routes} total={data.total} onClose={() => setOpen(false)} />}
    </>
  )
}

function OpenSportDialog({ routes, total, onClose }: { routes: PlannedRoute[]; total: number; onClose: () => void }) {
  const { t, i18n } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  const sharedId = useId()
  const [shared, setShared] = useState('')
  const [exceptions, setExceptions] = useState<Record<string, string>>({})
  const assignments = routeSportAssignments(routes, shared, exceptions)

  const save = useMutation({
    mutationFn: assignRouteSports,
    onSuccess: ({ assigned_route_ids }) => {
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      for (const id of assigned_route_ids) void queryClient.invalidateQueries({ queryKey: ['route', id] })
      addToast({ type: 'success', title: t('routesPage.openSport.saved', { count: assigned_route_ids.length }) })
      onClose()
    },
  })
  const close = save.isPending ? () => {} : onClose

  const sportOptions = routeSportOptions(supportedLanguageFrom(i18n.language)).map(({ sportType, subType, label }) => {
    const value = `${sportType}:${subType ?? ''}`
    return (
      <option key={value} value={value}>
        {label}
      </option>
    )
  })

  return (
    <ModalShell onClose={close} maxWidth="max-w-2xl" ariaLabelledBy={titleId} className="flex max-h-[90vh] flex-col">
      <ModalHeader titleId={titleId} onClose={close}>
        {t('routesPage.openSport.title')}
      </ModalHeader>
      <p className="mt-2 text-sm text-neutral-600 dark:text-neutral-400">{t('routesPage.openSport.intro')}</p>

      <div className="mt-4 grid items-center gap-2 sm:grid-cols-[1fr_16rem]">
        <label htmlFor={sharedId} className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
          {t('routesPage.openSport.forAll')}
        </label>
        <select id={sharedId} value={shared} onChange={e => setShared(e.target.value)} className={SELECT_CLASS}>
          <option value="">{t('routesPage.openSport.choose')}</option>
          {sportOptions}
        </select>
      </div>

      <ul className="mt-4 min-h-0 flex-1 divide-y divide-neutral-200 overflow-y-auto border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
        {routes.map(route => (
          <li key={route.id} className="grid items-center gap-2 py-2 sm:grid-cols-[1fr_16rem]">
            <div className="min-w-0">
              <p className="truncate text-sm text-neutral-900 dark:text-neutral-100">{route.name}</p>
              {route.total_distance_m != null && (
                <p className="text-xs text-neutral-500 dark:text-neutral-400">
                  {formatDistance(route.total_distance_m)}
                </p>
              )}
            </div>
            <select
              aria-label={t('routesPage.openSport.forRoute', { name: route.name })}
              value={exceptions[route.id] ?? ''}
              onChange={e => setExceptions(previous => ({ ...previous, [route.id]: e.target.value }))}
              className={SELECT_CLASS}
            >
              <option value="">{t('routesPage.openSport.sameAsAll')}</option>
              <option value={KEEP_OPEN}>{t('routesPage.openSport.keepOpen')}</option>
              {sportOptions}
            </select>
          </li>
        ))}
      </ul>

      {total > routes.length && (
        <p className="mt-3 text-xs text-neutral-500 dark:text-neutral-400">
          {t('routesPage.openSport.partial', { shown: routes.length, total })}
        </p>
      )}
      {save.isError && (
        <p role="alert" className="mt-3 text-sm text-red-600 dark:text-red-400">
          {t('routesPage.openSport.failed')}
        </p>
      )}

      <div className="mt-4 flex justify-end gap-3">
        <button
          type="button"
          onClick={close}
          disabled={save.isPending}
          className="cursor-pointer rounded-lg px-4 py-2 text-sm font-medium text-neutral-700 hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-50 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onClick={() => save.mutate(assignments)}
          disabled={save.isPending || assignments.length === 0}
          className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
        >
          {save.isPending
            ? t('routesPage.openSport.saving')
            : t('routesPage.openSport.save', { count: assignments.length })}
        </button>
      </div>
    </ModalShell>
  )
}
