import { apiClient } from './client'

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
