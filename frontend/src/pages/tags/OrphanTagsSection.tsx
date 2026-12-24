import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { deleteOrphanTag, type Tag } from '@/api/tags'
import { displayTagName } from '@/lib/i18nDisplay'

export function OrphanTagsSection({ tags }: { tags: Tag[] }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const deleteOrphanMut = useMutation({
    mutationFn: (name: string) => deleteOrphanTag(name),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      queryClient.invalidateQueries({ queryKey: ['activities-infinite'] })
      queryClient.invalidateQueries({ queryKey: ['activity'] })
    },
  })

  const orphans = tags.filter(tag => tag.category === 'orphan')
  if (orphans.length === 0) return null
  return (
    <div className="border border-amber-200 dark:border-amber-800 rounded-xl p-6 space-y-4">
      <div>
        <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('tagsPage.orphans.title')}</h2>
        <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('tagsPage.orphans.description')}</p>
      </div>
      <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
        <table className="w-full text-sm">
          <thead>
            <tr className="bg-neutral-50 dark:bg-neutral-900/50 border-b border-neutral-200 dark:border-neutral-800">
              <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                {t('tagsPage.table.tag')}
              </th>
              <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                {t('tagsPage.table.activities')}
              </th>
              <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                {t('tagsPage.table.actions')}
              </th>
            </tr>
          </thead>
          <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
            {orphans.map(tag => (
              <tr key={`orphan-${tag.name}`} className="group even:bg-neutral-50/50 dark:even:bg-neutral-800/20">
                <td className="px-4 py-3">
                  <span
                    className="inline-block px-2.5 py-1 rounded-full text-xs font-medium"
                    style={{ backgroundColor: '#9CA3AF', color: '#FFFFFF' }}
                  >
                    {displayTagName(tag, t)}
                  </span>
                </td>
                <td className="px-4 py-3 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                  {tag.activity_count}
                </td>
                <td className="px-4 py-3 text-right">
                  <div className="flex items-center justify-end gap-1.5 pointer-coarse:-my-2 pointer-coarse:-mr-2 pointer-coarse:[&>*]:p-3 opacity-0 group-hover:opacity-100 focus-within:opacity-100 pointer-coarse:opacity-100 transition-opacity">
                    <button
                      onClick={() => deleteOrphanMut.mutate(tag.name)}
                      disabled={deleteOrphanMut.isPending}
                      className="px-2.5 py-1 rounded-md text-xs font-medium text-red-600 dark:text-red-400 border border-red-200 dark:border-red-800 hover:bg-red-50 dark:hover:bg-red-950/30 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
                      aria-label={t('tagsBadges.remove', { tag: displayTagName(tag, t) })}
                      title={t('tagsPage.orphans.removeFromAll')}
                    >
                      {t('tagsPage.remove')}
                    </button>
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}
