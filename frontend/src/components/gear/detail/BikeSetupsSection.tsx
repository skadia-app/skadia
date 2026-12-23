import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  listBikeSetups,
  createBikeSetup,
  updateBikeSetup,
  deleteBikeSetup,
  activateBikeSetup,
  type BikeSetupCreatePayload,
  type BikeSetupUpdatePayload,
} from '@/api/gear'
import type { BikeSetupComponentSnapshot } from '@/api/types'
import { linkClass, mutedClass, secondaryClass, inputClass } from '../workshop/controls'
import { partPositionLabel } from '@/components/gear/workshop/partPresentation'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { componentTypeLabel } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatWeight } from '@/lib/units'
import BikeSetupForm from './BikeSetupForm'
import { gearCard, gearCardHeader, gearCardTitle } from './gearCard'

export default function BikeSetupsSection({ gearId }: { gearId: string }) {
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  const queryClient = useQueryClient()
  const [creating, setCreating] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)

  const { data: setups } = useQuery({
    queryKey: ['bike-setups', gearId],
    queryFn: () => listBikeSetups(gearId),
  })

  const selectedSetup =
    setups?.find(setup => setup.id === selectedId) ?? setups?.find(setup => setup.is_active) ?? setups?.[0]

  const createMut = useMutation({
    mutationFn: (data: BikeSetupCreatePayload) => createBikeSetup(gearId, data),
    onSuccess: created => {
      queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] })
      setCreating(false)
      setSelectedId(created.id)
    },
  })

  const updateMut = useMutation({
    mutationFn: ({ id, data }: { id: string; data: BikeSetupUpdatePayload }) => updateBikeSetup(id, data),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] })
      setEditingId(null)
    },
  })

  const deleteMut = useMutation({
    mutationFn: deleteBikeSetup,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] })
      setSelectedId(null)
      setDeleteConfirmId(null)
    },
  })

  const activateMut = useMutation({
    mutationFn: activateBikeSetup,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['bike-setups', gearId] }),
  })

  const canDelete = selectedSetup != null && (setups?.length ?? 0) > 1 && !selectedSetup.is_active

  const deleteBlocked = canDelete
    ? undefined
    : t(selectedSetup?.is_active ? 'gearPages.setups.activeDeleteDisabled' : 'gearPages.setups.minimumOne')
  const createForm = (
    <BikeSetupForm
      onSave={data => createMut.mutate(data)}
      onCancel={() => setCreating(false)}
      isSaving={createMut.isPending}
    />
  )

  return (
    <section className={gearCard} aria-labelledby="bike-setups-title">
      <div className={gearCardHeader}>
        <h2 id="bike-setups-title" className={gearCardTitle}>
          {t('gearPages.setups.title')}
        </h2>
        {!creating && (
          <button
            type="button"
            className={secondaryClass}
            onClick={() => {
              setCreating(true)
              setEditingId(null)
            }}
          >
            {t('gearPages.setups.new')}
          </button>
        )}
      </div>

      {creating && (
        <div className="border-b border-neutral-200 p-4 last:border-b-0 dark:border-neutral-800">{createForm}</div>
      )}
      {setups && !selectedSetup && !creating && <p className={`${mutedClass} p-4`}>{t('gearPages.setups.empty')}</p>}

      {selectedSetup && (
        <div className="space-y-4 p-4">
          <div className="flex flex-wrap items-center gap-2">
            <select
              value={selectedSetup.id}
              onChange={e => {
                setSelectedId(e.target.value)
                setEditingId(null)
                setDeleteConfirmId(null)
              }}
              className={`${inputClass} cursor-pointer sm:w-80`}
              aria-label={t('gearPages.setups.choose')}
            >
              {setups?.map(s => (
                <option key={s.id} value={s.id}>
                  {s.is_active ? `✓ ${s.name} (${t('gearPages.status.active').toLocaleLowerCase()})` : s.name}
                </option>
              ))}
            </select>
            {!selectedSetup.is_active && (
              <button
                type="button"
                className={secondaryClass}
                aria-describedby="bike-setup-activate-help"
                onClick={() => activateMut.mutate(selectedSetup.id)}
                disabled={activateMut.isPending}
              >
                {t('gearPages.statusActions.activate')}
              </button>
            )}
            {editingId !== selectedSetup.id && (
              <button type="button" className={secondaryClass} onClick={() => setEditingId(selectedSetup.id)}>
                {t('gearPages.actions.edit')}
              </button>
            )}
            {deleteConfirmId === selectedSetup.id ? (
              <span className="flex items-center gap-2 text-sm">
                <span>{t('gearPages.common.areYouSure')}</span>
                <button
                  type="button"
                  className={secondaryClass}
                  onClick={() => deleteMut.mutate(selectedSetup.id)}
                  disabled={deleteMut.isPending}
                >
                  {t('gearPages.common.yes')}
                </button>
                <button type="button" className={secondaryClass} onClick={() => setDeleteConfirmId(null)}>
                  {t('gearPages.common.no')}
                </button>
              </span>
            ) : (
              <button
                type="button"
                className={secondaryClass}
                aria-describedby={deleteBlocked ? 'bike-setup-delete-help' : undefined}
                onClick={() => setDeleteConfirmId(selectedSetup.id)}
                disabled={!canDelete}
              >
                {t('gearPages.actions.delete')}
              </button>
            )}
          </div>
          <div className={`${mutedClass} space-y-1`}>
            {!selectedSetup.is_active && <p id="bike-setup-activate-help">{t('gearPages.setups.activateHelp')}</p>}
            {deleteBlocked && <p id="bike-setup-delete-help">{deleteBlocked}</p>}
          </div>

          {editingId === selectedSetup.id ? (
            <BikeSetupForm
              setup={selectedSetup}
              onSave={data => updateMut.mutate({ id: selectedSetup.id, data })}
              onCancel={() => setEditingId(null)}
              isSaving={updateMut.isPending}
            />
          ) : (
            <div className="space-y-3 border-t border-neutral-200 pt-4 text-sm dark:border-neutral-800">
              <div className="flex items-center gap-2">
                <h3 className="font-medium text-neutral-900 dark:text-neutral-100">{selectedSetup.name}</h3>
                {selectedSetup.is_active && (
                  <span className="rounded bg-emerald-100 px-1.5 py-0.5 text-xs font-medium text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400">
                    {t('gearPages.status.active')}
                  </span>
                )}
              </div>

              {(selectedSetup.intended_use || selectedSetup.rider_weight_kg) && (
                <div className={`${mutedClass} flex flex-wrap gap-x-4`}>
                  {selectedSetup.intended_use && (
                    <span>{t('gearPages.setups.intendedUseValue', { value: selectedSetup.intended_use })}</span>
                  )}
                  {selectedSetup.rider_weight_kg && (
                    <span>
                      {t('gearPages.setups.riderWeightValue', {
                        value: formatWeight(selectedSetup.rider_weight_kg, unitOptions),
                      })}
                    </span>
                  )}
                </div>
              )}

              {/* The areas for which the setup holds values. */}
              <div className="flex flex-wrap gap-1.5 empty:hidden">
                {selectedSetup.suspension_front && <SetupTag label={t('gearPages.setups.frontSuspension')} />}
                {selectedSetup.suspension_rear && <SetupTag label={t('gearPages.setups.rearSuspension')} />}
                {selectedSetup.tires && <SetupTag label={t('gearPages.setups.tires')} />}
                {selectedSetup.contact_points && <SetupTag label={t('gearPages.setups.contactPoints')} />}
                {selectedSetup.brakes && <SetupTag label={t('gearPages.setups.brakes')} />}
                {selectedSetup.drivetrain && <SetupTag label={t('gearPages.setups.drivetrain')} />}
              </div>

              {selectedSetup.component_snapshot && (
                <SetupParts key={selectedSetup.id} snapshot={selectedSetup.component_snapshot} />
              )}

              {selectedSetup.notes && (
                <p className={`${mutedClass} max-w-prose whitespace-pre-wrap`}>{selectedSetup.notes}</p>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  )
}

/** The parts mounted when the setup was saved: a record only, so using the setup does not mount them again. */
function SetupParts({ snapshot }: { snapshot: BikeSetupComponentSnapshot }) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  // The record also lists parts that had already left the bike or were stored.
  const mounted = snapshot.components.filter(part => part.status === 'active' && !part.removed_at)
  return (
    <details>
      <summary className={`${linkClass} w-fit`}>
        {t('gearPages.setups.snapshotComponents', { count: mounted.length })}
      </summary>
      <p className={`${mutedClass} mt-2`}>{t('gearPages.setups.snapshotNote')}</p>
      <ul className="mt-2 divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
        {mounted.map(part => {
          const facts = [
            part.slot_key
              ? partPositionLabel(part.slot_key, undefined, language, schema)
              : (componentTypeLabel(schema, part.type_key || part.type, language) ?? part.type),
            [part.brand, part.model].filter(Boolean).join(' '),
          ].filter(fact => fact && fact !== part.name)
          return (
            <li key={part.id} className="grid gap-x-4 py-1.5 sm:grid-cols-2">
              <span className="font-medium wrap-anywhere">{part.name}</span>
              <span className="text-neutral-600 wrap-anywhere dark:text-neutral-400">{facts.join(' · ')}</span>
            </li>
          )
        })}
      </ul>
    </details>
  )
}

function SetupTag({ label }: { label: string }) {
  return (
    <span className="px-1.5 py-0.5 rounded text-xs bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
      {label}
    </span>
  )
}
