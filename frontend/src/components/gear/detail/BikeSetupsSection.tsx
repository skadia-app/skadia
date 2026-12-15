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
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatWeight } from '@/lib/units'
import BikeSetupForm from './BikeSetupForm'

export default function BikeSetupsSection({ gearId }: { gearId: string }) {
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  const queryClient = useQueryClient()
  const [creating, setCreating] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [snapshotOpen, setSnapshotOpen] = useState(false)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)

  const { data: setups } = useQuery({
    queryKey: ['bike-setups', gearId],
    queryFn: () => listBikeSetups(gearId),
  })

  const selectedSetup =
    setups?.find(setup => setup.id === selectedId) ?? setups?.find(setup => setup.is_active) ?? setups?.[0]
  const resolvedSelectedId = selectedSetup?.id ?? null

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

  if (!setups || setups.length === 0) {
    return (
      <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mb-3">
          {t('gearPages.setups.title')}
        </h2>
        {creating ? (
          <BikeSetupForm
            onSave={data => createMut.mutate(data)}
            onCancel={() => setCreating(false)}
            isSaving={createMut.isPending}
          />
        ) : (
          <div className="text-center py-4">
            <p className="text-sm text-neutral-400 mb-3">{t('gearPages.setups.empty')}</p>
            <button
              onClick={() => setCreating(true)}
              className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 cursor-pointer"
            >
              {t('gearPages.setups.new')}
            </button>
          </div>
        )}
      </div>
    )
  }

  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4">
      {/* Header row: dropdown + action buttons */}
      <div className="flex flex-wrap items-center gap-2 mb-4">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mr-1">
          {t('gearPages.setups.title')}
        </h2>

        {/* Setup selector dropdown */}
        <select
          value={resolvedSelectedId ?? ''}
          onChange={e => {
            setSelectedId(e.target.value)
            setEditingId(null)
            setSnapshotOpen(false)
          }}
          className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100 cursor-pointer"
          aria-label={t('gearPages.setups.choose')}
        >
          {setups.map(s => (
            <option key={s.id} value={s.id}>
              {s.is_active ? `✓ ${s.name} (${t('gearPages.status.active').toLocaleLowerCase()})` : s.name}
            </option>
          ))}
        </select>

        {/* Edit */}
        {editingId !== resolvedSelectedId && (
          <button
            onClick={() => setEditingId(resolvedSelectedId)}
            className="text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
          >
            {t('gearPages.actions.edit')}
          </button>
        )}

        {!creating && (
          <button
            onClick={() => {
              setCreating(true)
              setEditingId(null)
            }}
            className="text-xs text-accent-DEFAULT hover:text-accent-600 cursor-pointer"
          >
            {t('gearPages.setups.newShort')}
          </button>
        )}

        {/* Activate: only when not already active */}
        {selectedSetup && !selectedSetup.is_active && (
          <button
            onClick={() => activateMut.mutate(selectedSetup.id)}
            disabled={activateMut.isPending}
            className="text-xs text-emerald-500 hover:text-emerald-700 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('gearPages.statusActions.activate')}
          </button>
        )}

        {/* Delete: disabled when only setup or active */}
        {deleteConfirmId === resolvedSelectedId ? (
          <span className="flex items-center gap-1 text-xs">
            <span className="text-neutral-500">{t('gearPages.common.areYouSure')}</span>
            <button
              onClick={() => selectedSetup && deleteMut.mutate(selectedSetup.id)}
              disabled={deleteMut.isPending}
              className="text-rose-600 hover:text-rose-800 cursor-pointer disabled:opacity-50"
            >
              {t('gearPages.common.yes')}
            </button>
            <button
              onClick={() => setDeleteConfirmId(null)}
              className="text-neutral-500 hover:text-neutral-700 cursor-pointer"
            >
              {t('gearPages.common.no')}
            </button>
          </span>
        ) : (
          <button
            onClick={() => canDelete && setDeleteConfirmId(resolvedSelectedId)}
            disabled={!canDelete}
            title={
              !canDelete
                ? selectedSetup?.is_active
                  ? t('gearPages.setups.activeDeleteDisabled')
                  : t('gearPages.setups.minimumOne')
                : undefined
            }
            className="text-xs text-rose-500 hover:text-rose-700 cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {t('gearPages.actions.delete')}
          </button>
        )}
      </div>

      {/* Create form */}
      {creating && (
        <div className="mb-4 rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
          <BikeSetupForm
            onSave={data => createMut.mutate(data)}
            onCancel={() => setCreating(false)}
            isSaving={createMut.isPending}
          />
        </div>
      )}

      {/* Detail panel for selected setup */}
      {selectedSetup && (
        <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
          {editingId === selectedSetup.id ? (
            <BikeSetupForm
              setup={selectedSetup}
              onSave={data => updateMut.mutate({ id: selectedSetup.id, data })}
              onCancel={() => setEditingId(null)}
              isSaving={updateMut.isPending}
            />
          ) : (
            <div className="space-y-2 text-sm">
              <div className="flex items-center gap-2">
                <span className="font-medium text-neutral-900 dark:text-neutral-100">{selectedSetup.name}</span>
                {selectedSetup.is_active && (
                  <span className="px-1.5 py-0.5 rounded text-xs font-medium bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400">
                    {t('gearPages.status.active')}
                  </span>
                )}
              </div>

              {(selectedSetup.intended_use || selectedSetup.rider_weight_kg) && (
                <div className="text-xs text-neutral-500 dark:text-neutral-400 flex gap-3">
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

              {/* JSONB section tags */}
              <div className="flex flex-wrap gap-1.5">
                {selectedSetup.suspension_front && <SetupTag label={t('gearPages.setups.frontSuspension')} />}
                {selectedSetup.suspension_rear && <SetupTag label={t('gearPages.setups.rearSuspension')} />}
                {selectedSetup.tires && <SetupTag label={t('gearPages.setups.tires')} />}
                {selectedSetup.contact_points && <SetupTag label={t('gearPages.setups.contactPoints')} />}
                {selectedSetup.brakes && <SetupTag label={t('gearPages.setups.brakes')} />}
                {selectedSetup.drivetrain && <SetupTag label={t('gearPages.setups.drivetrain')} />}
              </div>

              {/* Component snapshot section */}
              {selectedSetup.component_snapshot && (
                <div className="mt-2">
                  <button
                    type="button"
                    onClick={() => setSnapshotOpen(o => !o)}
                    className="flex items-center gap-1 text-xs text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 cursor-pointer"
                    aria-expanded={snapshotOpen}
                  >
                    <span>{snapshotOpen ? '▼' : '▶'}</span>
                    <span>
                      {t('gearPages.setups.snapshotComponents', {
                        count: selectedSetup.component_snapshot.components.length,
                      })}
                    </span>
                  </button>
                  {snapshotOpen && (
                    <div className="mt-1.5 rounded-lg border border-neutral-100 dark:border-neutral-800 p-2 space-y-1">
                      <p
                        className="text-xs text-neutral-500 dark:text-neutral-400 flex items-start gap-1"
                        role="note"
                        aria-label={t('gearPages.setups.snapshotNote')}
                      >
                        <span>ℹ</span>
                        <span>{t('gearPages.setups.snapshotNote')}</span>
                      </p>
                      <ul className="space-y-0.5">
                        {selectedSetup.component_snapshot.components.map(c => (
                          <li key={c.id} className="text-xs text-neutral-700 dark:text-neutral-300">
                            <span className="font-medium">{c.name}</span>
                            <span className="text-neutral-500 dark:text-neutral-500"> · {c.type}</span>
                            {(c.brand || c.model) && (
                              <span className="text-neutral-500 dark:text-neutral-500">
                                {' · '}
                                {[c.brand, c.model].filter(Boolean).join(' ')}
                              </span>
                            )}
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                </div>
              )}

              {selectedSetup.notes && (
                <p className="text-xs text-neutral-500 dark:text-neutral-400 italic">{selectedSetup.notes}</p>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  )
}

function SetupTag({ label }: { label: string }) {
  return (
    <span className="px-1.5 py-0.5 rounded text-xs bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400">
      {label}
    </span>
  )
}
