import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Heart } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { apiClient } from '@/api/client'
import { headerButtonClass } from './headerButton'

interface FavoriteButtonProps {
  segmentId: string
  /** Shows only the symbol; the label stays for screen readers. */
  iconOnly?: boolean
}

export function FavoriteButton({ segmentId, iconOnly }: FavoriteButtonProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()

  const { data } = useQuery({
    queryKey: ['segment-favorite', segmentId],
    queryFn: () => apiClient<{ favorite: boolean }>(`/segments/${segmentId}/favorite`),
  })

  const isFavorite = data?.favorite ?? false

  const mutation = useMutation({
    mutationFn: (fav: boolean) =>
      apiClient<unknown>(`/segments/${segmentId}/favorite`, {
        method: fav ? 'DELETE' : 'POST',
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['segment-favorite', segmentId] }),
  })

  const label = t('segmentDetail.header.favorite')
  return (
    <button
      type="button"
      onClick={() => mutation.mutate(isFavorite)}
      disabled={mutation.isPending}
      aria-pressed={isFavorite}
      aria-label={iconOnly ? label : undefined}
      title={iconOnly ? label : undefined}
      className={headerButtonClass(isFavorite, iconOnly)}
    >
      <Heart size={iconOnly ? 16 : 14} fill={isFavorite ? 'currentColor' : 'none'} aria-hidden="true" />
      {!iconOnly && label}
    </button>
  )
}
