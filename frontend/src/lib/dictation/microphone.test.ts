import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { microphoneAllowedHere, openMicrophone } from './microphone'

const track = { stop: vi.fn(), onended: null as (() => void) | null }
const getUserMedia = vi.fn()
const addModule = vi.fn()
const close = vi.fn(async () => {})
let node: { port: { onmessage?: (e: { data: Float32Array }) => void } }

beforeEach(() => {
  vi.resetAllMocks()
  close.mockResolvedValue()
  getUserMedia.mockResolvedValue({ getTracks: () => [track] })
  vi.stubGlobal('navigator', { mediaDevices: { getUserMedia } })
  vi.stubGlobal(
    'AudioContext',
    class {
      sampleRate = 48_000
      audioWorklet = { addModule }
      createMediaStreamSource = () => ({ connect: () => {} })
      resume = async () => {}
      close = close
    },
  )
  vi.stubGlobal(
    'AudioWorkletNode',
    class {
      port = {}
      constructor() {
        node = this
      }
    },
  )
})
afterEach(() => void vi.unstubAllGlobals())

const handlers = { onAudio: vi.fn(), onLost: vi.fn() }

it('hands over 16 kHz audio with its loudness until it is closed', async () => {
  const stop = await openMicrophone(handlers)
  node.port.onmessage?.({ data: new Float32Array(1_024).fill(0.5) })
  const [pcm, loudness] = handlers.onAudio.mock.calls[0]
  expect(pcm.length).toBeGreaterThan(300)
  expect(pcm.length).toBeLessThan(350)
  expect(loudness).toBeCloseTo(0.5)
  track.onended?.()
  expect(handlers.onLost).toHaveBeenCalledOnce()

  stop()
  expect(track.stop).toHaveBeenCalledOnce()
  expect(close).toHaveBeenCalledOnce()
  expect(track.onended).toBeNull()
})

it.each([
  ['NotAllowedError', 'denied'],
  ['NotFoundError', 'missing'],
  ['NotReadableError', 'busy'],
  ['TypeError', 'broken'],
])('names the reason for %s', async (name, problem) => {
  getUserMedia.mockRejectedValue(Object.assign(new Error(), { name }))
  await expect(openMicrophone(handlers)).rejects.toMatchObject({ problem })
})

it('lets go of the microphone when the recorder does not start', async () => {
  addModule.mockRejectedValue(new Error())
  await expect(openMicrophone(handlers)).rejects.toMatchObject({ problem: 'broken' })
  expect(track.stop).toHaveBeenCalledOnce()
  expect(close).toHaveBeenCalledOnce()
})

it('is only there on pages that the browser trusts', () => {
  expect(microphoneAllowedHere()).toBe(true)
  vi.stubGlobal('isSecureContext', false)
  expect(microphoneAllowedHere()).toBe(false)
})
