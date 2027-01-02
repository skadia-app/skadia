import type { SupportedLanguage } from '@/i18n/languages'
import { type Recognized, RecognitionError, type RequestProblem } from '@/lib/dictation/transcriber'
import { getToken } from '@/lib/auth'
import { apiClient, ApiError } from './client'

export const SPEECH_MODELS = ['off', 'nano', 'large'] as const
export type SpeechModel = (typeof SPEECH_MODELS)[number]

type SpeechState = 'off' | 'unavailable' | 'missing' | 'loading' | 'ready' | 'failed'

export interface SpeechStatus {
  state: SpeechState
  /** Bytes of the model that are on the server already. */
  present: number
  size: number
}

export interface AdminSpeechStatus extends SpeechStatus {
  model: SpeechModel
  reason?: string
  /** Models on the server with their size in bytes. */
  installed: Record<string, number>
}

export const getAdminSpeech = () => apiClient<AdminSpeechStatus>('/admin/speech')

/** Lets the server download the chosen model if it is missing. */
export const prepareSpeech = () => apiClient<SpeechStatus>('/speech/prepare', { method: 'POST' })

/** Whether dictation can be used. Asking never starts a download. */
export const getSpeech = () => apiClient<SpeechStatus>('/speech')

/** The language of the recording; `auto` leaves it to the model. */
export type SpeechLanguage = SupportedLanguage | 'auto'

/**
 * Turns 16 kHz mono PCM with 16 bits into text. Without audio, the server only
 * loads the model. The same audio may be sent again.
 */
export async function recognizeSpeech(
  pcm: Int16Array<ArrayBuffer>,
  language: SpeechLanguage,
  final: boolean,
  signal: AbortSignal,
): Promise<Recognized> {
  const query = new URLSearchParams({ language: language === 'auto' ? '' : language, final: final ? '1' : '0' })
  try {
    return await apiClient<Recognized>(`/speech/recognize?${query}`, {
      method: 'POST',
      body: new Blob([pcm]),
      retryAfterRefresh: true,
      signal,
    })
  } catch (error) {
    if (!(error instanceof ApiError)) throw error
    throw new RecognitionError(problemOf(error), Number(error.json?.retry_after ?? 0) * 1_000)
  }
}

function problemOf({ status, json }: ApiError): RequestProblem {
  // With the token still there, the session could only not be renewed at the moment.
  if (status === 401) return getToken() ? 'again' : 'signedOut'
  if (json?.code === 'speech_off') return 'off'
  if (status === 504) return 'tooSlow'
  // The model may still be loading, e.g. after the administrator changed it.
  return status === 409 || status === 429 || status >= 500 ? 'again' : 'refused'
}
