import workletUrl from './recorder.worklet.js?url&no-inline'
import { Resampler } from './resampler'

export type MicrophoneProblem = 'denied' | 'missing' | 'busy' | 'broken'

export class MicrophoneError extends Error {
  constructor(public readonly problem: MicrophoneProblem) {
    super(`microphone ${problem}`)
    this.name = 'MicrophoneError'
  }
}

export interface MicrophoneHandlers {
  /** A few hundredths of a second of 16 kHz audio with its loudness (0 to 1). */
  onAudio: (pcm: Int16Array, loudness: number) => void
  /** The microphone was unplugged or taken away. */
  onLost: () => void
}

const PROBLEMS: Record<string, MicrophoneProblem> = {
  NotAllowedError: 'denied',
  SecurityError: 'denied',
  NotFoundError: 'missing',
  OverconstrainedError: 'missing',
  NotReadableError: 'busy',
  AbortError: 'busy',
}

/** Only pages over HTTPS or from localhost get the microphone. */
export function microphoneAllowedHere(): boolean {
  return (
    window.isSecureContext !== false && Boolean(navigator.mediaDevices?.getUserMedia) && 'AudioWorkletNode' in window
  )
}

/** Opens the microphone, after asking for it where necessary. Returns how to close it. */
export async function openMicrophone({ onAudio, onLost }: MicrophoneHandlers): Promise<() => void> {
  let stream: MediaStream
  try {
    stream = await navigator.mediaDevices.getUserMedia({
      audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true },
    })
  } catch (error) {
    throw new MicrophoneError(PROBLEMS[error instanceof Error ? error.name : ''] ?? 'broken')
  }
  let context: AudioContext | undefined
  const close = () => {
    for (const track of stream.getTracks()) {
      track.onended = null
      track.stop()
    }
    void context?.close().catch(() => {})
  }
  try {
    context = new AudioContext()
    await context.audioWorklet.addModule(workletUrl)
    const resampler = new Resampler(context.sampleRate)
    const recorder = new AudioWorkletNode(context, 'skadia-recorder', {
      numberOfOutputs: 0,
      channelCount: 1,
      channelCountMode: 'explicit',
    })
    recorder.port.onmessage = ({ data }: MessageEvent<Float32Array>) => onAudio(resampler.push(data), loudnessOf(data))
    context.createMediaStreamSource(stream).connect(recorder)
    await context.resume()
  } catch {
    close()
    throw new MicrophoneError('broken')
  }
  for (const track of stream.getTracks()) track.onended = onLost
  return close
}

function loudnessOf(samples: Float32Array): number {
  let sum = 0
  for (const sample of samples) sum += sample * sample
  return Math.sqrt(sum / samples.length)
}
