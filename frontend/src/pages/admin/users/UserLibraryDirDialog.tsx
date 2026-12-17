import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { ModalShell } from '@/components/ui/ModalShell'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { FolderEdit, Loader2, RefreshCw } from 'lucide-react'
import type { AdminUser } from '@/api/auth'
import { getAdminUserLibraryDir, adminSetUserLibraryDir, adminRenameUser, API_STATUS } from '@/api/shadowfs'

const FILE_TYPES_FOR_RENAME = ['activity', 'media', 'document', 'health', 'route'] as const

export function UserLibraryDirDialog({ user, onClose }: { user: AdminUser; onClose: () => void }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  const { data, isLoading, isError } = useQuery({
    queryKey: ['admin-user-library-dir', user.id],
    queryFn: () => getAdminUserLibraryDir(user.id),
  })

  const [inputValue, setInputValue] = useState<string | null>(null)
  const current = inputValue ?? data?.library_dir_name ?? ''

  const setDirMutation = useMutation({
    mutationFn: (name: string | null) => adminSetUserLibraryDir(user.id, name),
    onSuccess: res => {
      if (res.status === API_STATUS.libraryDirNameTaken) {
        addToast({ type: 'warning', title: t('libraryLabels.labels.toastLibraryDirTaken'), duration: 0 })
        return
      }
      if (res.status === API_STATUS.libraryDirNameClashesUUID) {
        addToast({ type: 'warning', title: t('libraryLabels.labels.toastLibraryDirClashesUUID'), duration: 0 })
        return
      }
      queryClient.invalidateQueries({ queryKey: ['admin-user-library-dir', user.id] })
      setInputValue(null)
      addToast({ type: 'success', title: t('libraryLabels.labels.toastSaved') })
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: t('common.error'), message: err.message, duration: 0 })
    },
  })

  const renameMutation = useMutation({
    mutationFn: (fileType: string) => adminRenameUser(user.id, fileType),
    onSuccess: () => {
      addToast({ type: 'success', title: t('libraryLabels.labels.toastRenameStarted') })
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: t('common.error'), message: err.message, duration: 0 })
    },
  })

  function handleSave() {
    const trimmed = current.trim()
    setDirMutation.mutate(trimmed || null)
  }

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-md">
      <div className="space-y-5">
        <div className="flex items-center gap-3">
          <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-full bg-blue-500/10">
            <FolderEdit className="h-5 w-5 text-blue-600 dark:text-blue-400" />
          </div>
          <div>
            <h2 className="text-lg font-semibold">{t('libraryLabels.labels.editLibraryDirMenuItem')}</h2>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{user.username}</p>
          </div>
        </div>

        {isLoading && (
          <div className="flex justify-center py-4">
            <Loader2 className="h-5 w-5 animate-spin text-neutral-400" />
          </div>
        )}

        {isError && <p className="py-2 text-sm text-red-500">{t('libraryLabels.labels.loadLibraryDirErrorTitle')}</p>}

        {!isLoading && !isError && data && (
          <>
            {/* Library-Dir-Name edit */}
            <div className="space-y-2">
              <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('libraryLabels.labels.libraryDirPrefix')}
              </label>
              <div className="flex gap-2">
                <input
                  type="text"
                  value={current}
                  onChange={e => setInputValue(e.target.value)}
                  placeholder={user.id}
                  className={`${AUTH_INPUT_CLASS} flex-1`}
                  disabled={setDirMutation.isPending}
                />
                <button
                  onClick={handleSave}
                  disabled={setDirMutation.isPending}
                  className="flex shrink-0 cursor-pointer items-center gap-1.5 rounded-lg bg-accent-DEFAULT px-3 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
                >
                  {setDirMutation.isPending ? <Loader2 className="h-4 w-4 animate-spin" /> : null}
                  {t('common.save')}
                </button>
              </div>
              <p className="text-xs text-neutral-500 dark:text-neutral-400">
                {t('libraryLabels.labels.effectiveLabel')}{' '}
                <code className="rounded bg-neutral-100 px-1 py-0.5 font-mono text-xs dark:bg-neutral-800">
                  {inputValue != null && inputValue.trim() ? inputValue.trim() : data.effective_name}
                </code>
              </p>
              {!current.trim() && data.library_dir_name && (
                <p className="text-xs text-amber-600 dark:text-amber-400">
                  {t('libraryLabels.labels.resetToUUIDHint')}
                </p>
              )}
            </div>

            {/* Rename buttons per file type */}
            <div className="space-y-2">
              <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('libraryLabels.labels.executeRenameButton')}
              </p>
              <div className="flex flex-wrap gap-2">
                {FILE_TYPES_FOR_RENAME.map(ft => (
                  <button
                    key={ft}
                    onClick={() => renameMutation.mutate(ft)}
                    disabled={renameMutation.isPending}
                    className="flex cursor-pointer items-center gap-1.5 rounded border border-neutral-300 px-3 py-1.5 text-xs font-medium text-neutral-700 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    {renameMutation.isPending ? (
                      <Loader2 className="h-3 w-3 animate-spin" />
                    ) : (
                      <RefreshCw className="h-3 w-3" />
                    )}
                    {t(`fileTypes.${ft}`)}
                  </button>
                ))}
              </div>
              <p className="text-xs text-neutral-500 dark:text-neutral-400">
                {t('libraryLabels.labels.renameJobBackgroundHint')}
              </p>
            </div>
          </>
        )}

        <div className="flex justify-end border-t border-neutral-100 pt-3 dark:border-neutral-800">
          <button
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-600 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-400 dark:hover:bg-neutral-800"
          >
            {t('common.close')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
