import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { useLocation } from 'react-router-dom'
import { getSpeech, prepareSpeech, recognizeSpeech, type SpeechLanguage, type SpeechStatus } from '@/api/speech'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useShortcut } from '@/hooks/useShortcut'
import { useSpeechLanguage } from '@/hooks/useSpeechLanguage'
import { featureConfigured } from '@/lib/deploymentCapabilities'
import { DictationController, type Notice } from '@/lib/dictation/controller'
import { microphoneAllowedHere, openMicrophone } from '@/lib/dictation/microphone'
import { focusedTextField } from '@/lib/dictation/textField'
import { type Toast, useToast } from '@/lib/toast'
import { useCurrentUserId, useUser } from '@/providers/UserProvider'
import { type DictationAvailability, DictationContext, type DictationContextValue } from './dictationContext'
import { FloatingCapsule } from './FloatingCapsule'

/** A shorter press switches the recording on, a longer one records while the keys are held. */
const HOLD_MS = 300
const STATUS_REFRESH_MS = 60_000
const HINTS = 'dictation-hints'
const UNFINISHED = 'dictation-unfinished'
const INCOMPLETE = 'dictation-incomplete'

const AVAILABILITY: Record<SpeechStatus['state'], DictationAvailability> = {
  off: 'hidden',
  unavailable: 'hidden',
  missing: 'loading',
  loading: 'loading',
  failed: 'failed',
  ready: 'ready',
}

/** Dictation for everything below it. */
export function DictationProvider({ children }: { children: ReactNode }) {
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  const { pathname } = useLocation()
  const { locale } = useUser()
  const { availability, refresh } = useAvailability()
  const { choice } = useSpeechLanguage(availability !== 'hidden')

  const notify = ({ group = HINTS, ...toast }: Message) => {
    // A notice replaces the one before of its kind. What still holds audio or text stays.
    if (group !== UNFINISHED) clearGroup(group)
    addToast({ ...toast, group })
  }
  const show = (notice: Notice) => notify(toastOf(notice, t, text => void copy(text)))
  const copy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
    } catch {
      // The press closed the notice with the only copy of the text.
      show({ kind: 'leftover', text })
      notify({ type: 'error', title: t('dictation.copyFailed') })
    }
  }
  const language: SpeechLanguage = choice === 'interface' ? locale : choice
  const latest = useRef({ language, notify, show, refresh, t })
  useLayoutEffect(() => {
    latest.current = { language, notify, show, refresh, t }
  })
  const [controller] = useState(
    () =>
      new DictationController({
        openMicrophone,
        recognize: (pcm, final, signal) => recognizeSpeech(pcm, latest.current.language, final, signal),
        notify: notice => {
          latest.current.show(notice)
          if (notice.kind === 'off') latest.current.refresh()
        },
      }),
  )
  const dictations = useSyncExternalStore(controller.subscribe, controller.getSnapshot)

  const [claimed] = useState(() => new Set<HTMLElement>())
  const value = useMemo<DictationContextValue>(
    () => ({
      availability,
      dictations,
      start: field => {
        if (availability === 'ready') void controller.start(field)
        else latest.current.notify({ type: 'info', title: latest.current.t(`dictation.unavailable.${availability}`) })
      },
      stop: dictation => controller.stop(dictation),
      complete: field => controller.complete(field),
      claim: field => {
        claimed.add(field)
        return () => claimed.delete(field)
      },
    }),
    [availability, dictations, controller, claimed],
  )

  const pressedAt = useRef(0)
  useShortcut('dictation', {
    enabled: availability !== 'hidden' || dictations.length > 0,
    onPress: e => {
      if (e.repeat) return
      pressedAt.current = 0
      const field = focusedTextField()
      const { listening } = controller
      if (listening && (!field || field === listening.field)) return controller.stop()
      if (!field) return void notify({ type: 'info', title: t('dictation.noField') })
      pressedAt.current = Date.now()
      value.start(field)
    },
    onRelease: () => {
      if (pressedAt.current > 0 && Date.now() - pressedAt.current >= HOLD_MS) controller.stop()
      pressedAt.current = 0
    },
  })

  // Esc belongs to the recording as long as there is one, not to the dialog behind it.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.isComposing || controller.getSnapshot().length === 0) return
      e.preventDefault()
      e.stopImmediatePropagation()
      controller.discard()
    }
    window.addEventListener('keydown', onKeyDown, true)
    return () => window.removeEventListener('keydown', onKeyDown, true)
  }, [controller])

  useEffect(() => controller.stop(), [pathname, controller])

  // The next account must neither get the audio nor see the text.
  useEffect(
    () => () => {
      controller.discard()
      clearGroup(HINTS)
      clearGroup(UNFINISHED)
      clearGroup(INCOMPLETE)
    },
    [controller, clearGroup],
  )

  const phase = dictations.at(-1)?.phase
  return (
    <DictationContext value={value}>
      {children}
      <p role="status" className="sr-only">
        {phase && phase !== 'starting' && t(`dictation.phases.${phase}`)}
      </p>
      {dictations
        .filter(dictation => !claimed.has(dictation.field))
        .map(dictation => (
          <FloatingCapsule key={dictation.id} dictation={dictation} onStop={() => controller.stop(dictation)} />
        ))}
    </DictationContext>
  )
}

/** Asks the server whether dictation is ready and has a missing model loaded. */
function useAvailability(): { availability: DictationAvailability; refresh: () => void } {
  const client = useQueryClient()
  const userId = useCurrentUserId()
  const { data: capabilities } = useCapabilities()
  const queryKey = ['speech', userId]
  const { data } = useQuery({
    queryKey,
    queryFn: async () => {
      const status = await getSpeech()
      // Without a click: whoever signs in first finds the model there later.
      // Where the browser never gives the microphone, nobody could use it.
      return status.state === 'missing' && microphoneAllowedHere() ? prepareSpeech() : status
    },
    enabled: featureConfigured(capabilities, 'ml_service'),
    refetchInterval: STATUS_REFRESH_MS,
    retry: false,
  })
  const availability = data ? AVAILABILITY[data.state] : 'hidden'
  return {
    availability: availability !== 'hidden' && !microphoneAllowedHere() ? 'insecure' : availability,
    refresh: () => void client.invalidateQueries({ queryKey }),
  }
}

interface Message extends Omit<Toast, 'id' | 'group'> {
  /** Hints by default. */
  group?: string
}

type Translate = ReturnType<typeof useTranslation>['t']

function toastOf(notice: Notice, t: Translate, copy: (text: string) => void): Message {
  switch (notice.kind) {
    case 'microphone':
      return { type: 'error', title: t(`dictation.microphone.${notice.problem}`), duration: 0 }
    case 'silence':
      return { type: 'info', title: t('dictation.silence') }
    case 'incomplete':
      return { type: 'warning', title: t('dictation.incomplete'), duration: 0, group: INCOMPLETE }
    case 'off':
      return { type: 'warning', title: t('dictation.off'), duration: 0 }
    case 'unfinished':
      return {
        type: 'error',
        title: t(`dictation.unfinished.${notice.failure}`),
        duration: 0,
        group: UNFINISHED,
        action: { label: t('dictation.retry'), onClick: notice.retry },
      }
    case 'leftover':
      return {
        type: 'warning',
        title: t('dictation.leftover'),
        message: notice.text,
        duration: 0,
        group: UNFINISHED,
        action: { label: t('dictation.copy'), onClick: () => copy(notice.text) },
      }
  }
}
