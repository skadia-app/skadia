import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { putAdminSettings } from '@/api/adminSettings'
import { type AdminSpeechStatus, getAdminSpeech, prepareSpeech, SPEECH_MODELS, type SpeechModel } from '@/api/speech'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { fmtBytes, fmtKnownBytes } from '@/lib/format'
import { useToast } from '@/lib/toast'

const SPEECH_KEY = ['admin-speech'] as const
const REFRESH_MS: Partial<Record<AdminSpeechStatus['state'], number>> = { loading: 2_000, missing: 5_000 }
const PREFIX = 'settings.speechModel'
const REASONS = 'settings.adminSystemStatus.photoModels.reasons'

// Download and the highest memory use measured on the CPU, in bytes. A graphics card needs slightly less.
const SIZES: Record<Exclude<SpeechModel, 'off'>, { download: number; memory: number }> = {
  nano: { download: 529_038_336, memory: 700 * 1024 ** 2 },
  large: { download: 2_353_602_912, memory: 2.4 * 1024 ** 3 },
}

/** The model that recognizes dictation, for everyone on this server. */
export function SpeechModelSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  // Saving is a step of its own: the arrow keys pass models on the way, and each one is a large download.
  const [draft, setDraft] = useState<SpeechModel | null>(null)
  const { data: status, isError } = useQuery({
    queryKey: SPEECH_KEY,
    queryFn: getAdminSpeech,
    // A missing model may be downloading in another instance of the service.
    refetchInterval: query => REFRESH_MS[query.state.data?.state ?? 'ready'] ?? 30_000,
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: SPEECH_KEY })
  const choose = useMutation({
    // One after the other, so that the latest choice wins even if the section was closed in between.
    scope: { id: 'speech-model' },
    mutationFn: (model: SpeechModel) => putAdminSettings({ 'speech.model': model }),
    onSuccess: async (_, saved) => {
      await refresh()
      // Another model may have been selected in the meantime.
      setDraft(current => (current === saved ? null : current))
    },
    onError: () => addToast({ type: 'error', title: t(`${PREFIX}.saveFailed`), duration: 0 }),
  })
  const download = useMutation({
    mutationFn: prepareSpeech,
    onSettled: refresh,
    onError: () => addToast({ type: 'error', title: t(`${PREFIX}.downloadFailed`), duration: 0 }),
  })
  const selected = draft ?? status?.model

  return (
    <SettingsSection title={t(`${PREFIX}.title`)} description={t(`${PREFIX}.description`)}>
      {isError && (
        <p role="alert" className="text-sm text-red-500 dark:text-red-400">
          {t(`${PREFIX}.loadFailed`)}
        </p>
      )}
      {status && (
        <>
          <fieldset className="space-y-2">
            <legend className="sr-only">{t(`${PREFIX}.title`)}</legend>
            {SPEECH_MODELS.map(model => (
              <label
                key={model}
                className={`flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2 ${
                  selected === model
                    ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
                    : 'border-neutral-200 dark:border-neutral-700'
                }`}
              >
                <input
                  type="radio"
                  name="speech-model"
                  className="mt-1 accent-accent-DEFAULT"
                  checked={selected === model}
                  onChange={() => setDraft(model)}
                />
                <span className="min-w-0">
                  <span className="block text-sm font-medium text-neutral-900 dark:text-neutral-100">
                    {t(`${PREFIX}.models.${model}.label`)}{' '}
                    {status.installed[model] !== undefined && (
                      <span className="ml-1 text-xs font-normal text-neutral-500 dark:text-neutral-400">
                        {t(`${PREFIX}.installed`)}
                      </span>
                    )}
                  </span>
                  <span className="mt-0.5 block text-xs text-neutral-500 dark:text-neutral-400">
                    {t(`${PREFIX}.models.${model}.description`)}
                  </span>
                  {model !== 'off' && (
                    <span className="mt-0.5 block text-xs text-neutral-500 dark:text-neutral-400">
                      {t(`${PREFIX}.sizes`, {
                        download: fmtBytes(SIZES[model].download),
                        memory: fmtBytes(SIZES[model].memory),
                      })}
                    </span>
                  )}
                </span>
              </label>
            ))}
          </fieldset>
          {selected !== undefined && selected !== status.model && (
            <button
              type="button"
              disabled={choose.isPending}
              onClick={() => choose.mutate(selected)}
              className="cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {t(`${PREFIX}.apply`)}
            </button>
          )}
          <ModelState status={status} busy={download.isPending} onDownload={() => download.mutate()} />
        </>
      )}
    </SettingsSection>
  )
}

interface ModelStateProps {
  status: AdminSpeechStatus
  busy: boolean
  onDownload: () => void
}

function ModelState({ status, busy, onDownload }: ModelStateProps) {
  const { t } = useTranslation()
  if (status.state === 'off') return null
  const reason = t(`${REASONS}.${status.reason || 'unknown'}`, { defaultValue: t(`${REASONS}.unknown`) })
  // With all bytes there, the server checks the files before it uses them.
  const checking = status.state === 'loading' && status.size > 0 && status.present >= status.size
  const text = t(`${PREFIX}.states.${checking ? 'checking' : status.state}`, {
    reason,
    present: fmtKnownBytes(status.present),
    size: fmtBytes(status.size),
  })
  return (
    <div className="space-y-2 text-sm text-neutral-700 dark:text-neutral-300">
      <p role={status.state === 'loading' ? undefined : 'status'}>{text}</p>
      {status.state === 'loading' && !checking && (
        <div className="h-1.5 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700">
          <div
            role="progressbar"
            aria-label={t(`${PREFIX}.progress`)}
            aria-valuemin={0}
            aria-valuemax={status.size}
            aria-valuenow={status.present}
            aria-valuetext={text}
            className="h-full rounded-full bg-accent-DEFAULT transition-[width] duration-500"
            style={{ width: `${status.size > 0 ? (status.present / status.size) * 100 : 0}%` }}
          />
        </div>
      )}
      {(status.state === 'missing' || (status.state === 'failed' && status.reason !== 'runtime')) && (
        <button
          type="button"
          disabled={busy}
          onClick={onDownload}
          className="rounded-lg border border-neutral-300 px-3 py-1.5 text-sm font-medium text-neutral-700 transition-colors cursor-pointer hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-50 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
        >
          {t(`${PREFIX}.download`)}
        </button>
      )}
    </div>
  )
}
