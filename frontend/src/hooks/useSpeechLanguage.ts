import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { apiClient } from '@/api/client'
import type { SpeechLanguage } from '@/api/speech'
import { isSupportedLanguage } from '@/i18n/languages'
import { useCurrentUserId } from '@/providers/UserProvider'

/** `interface` follows the language of the user interface. */
export type SpeechLanguageChoice = SpeechLanguage | 'interface'

/** The language the account dictates in. Unknown stored values count as the default. */
export function useSpeechLanguage(enabled = true) {
  const client = useQueryClient()
  const key = ['ml-user-settings', 'speech-language', useCurrentUserId()]
  const { data, isSuccess } = useQuery({
    queryKey: key,
    queryFn: () => apiClient<Record<string, unknown> | null>('/settings/ml/user'),
    enabled,
    select: settings => toChoice(settings?.speech_language),
  })
  const { mutate, isPending } = useMutation({
    mutationFn: (choice: SpeechLanguageChoice) =>
      apiClient('/settings/ml/user/speech_language', { method: 'PUT', body: choice }),
    onSuccess: () => client.invalidateQueries({ queryKey: key }),
  })
  return { choice: data ?? 'interface', isLoaded: isSuccess, save: mutate, isSaving: isPending }
}

function toChoice(stored: unknown): SpeechLanguageChoice {
  return typeof stored === 'string' && (stored === 'auto' || isSupportedLanguage(stored)) ? stored : 'interface'
}
