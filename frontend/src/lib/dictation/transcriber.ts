import { SAMPLE_RATE } from './resampler'

/** The rhythm of a recording, in seconds of audio unless stated otherwise. */
export const TIMING = {
  /** Quiet after speech that is worth a request. */
  rest: 0.8,
  /** With part of it still open, ask once more after this much longer. */
  restAgain: 1.8,
  /** At the latest this long after the previous request. */
  interval: 10,
  /** One request holds at most this much. */
  request: 40,
  /** From here on, the next request follows at once. */
  backlog: 30,
  /** More than this without an answer ends the recording. */
  unconfirmed: 180,
  /** So much confirmed audio without speech ends the recording. */
  silence: 60,
  /** Once the recording is over, failures may last this long, in milliseconds. */
  patience: 30_000,
  /** Time limit of one request, in milliseconds. The server answers within 110 s. */
  answer: 120_000,
}

export interface Recognized {
  text: string
  /** How much of the audio is done with. */
  samples: number
  speech: boolean
  /** The model stopped early, so words are missing. */
  incomplete?: boolean
}

export type RequestProblem =
  /** Worth another attempt, e.g. without a connection or while another recording is recognized. */
  | 'again'
  | 'tooSlow'
  /** Dictation was switched off on the server. */
  | 'off'
  /** The session is over. */
  | 'signedOut'
  | 'refused'

export class RecognitionError extends Error {
  constructor(
    public readonly problem: RequestProblem,
    /** Milliseconds the server asks to wait. */
    public readonly wait = 0,
  ) {
    super(`recognition ${problem}`)
    this.name = 'RecognitionError'
  }
}

/** Why it ended before all audio was recognized. */
export type Failure = 'tooSlow' | 'behind' | 'failed' | 'off' | 'signedOut'

export interface TranscriberPorts {
  recognize: (pcm: Int16Array<ArrayBuffer>, final: boolean, signal: AbortSignal) => Promise<Recognized>
  onText: (text: string) => void
  /** Words are missing in the text. Asking again would not bring them. */
  onIncomplete: () => void
  onSilence: () => void
  onDone: () => void
  onFailure: (failure: Failure) => void
}

const samples = (seconds: number) => seconds * SAMPLE_RATE

/**
 * Turns the audio of one recording into text. The server keeps nothing between
 * two requests: this side holds the audio until an answer confirms it, and
 * sends it again when the answer gets lost. There is never more than one
 * request at a time, so nothing is recognized twice or out of order.
 */
export class Transcriber {
  private readonly audio = new AudioQueue()
  private readonly loud = new LoudnessGate()
  private request: AbortController | null = null
  private retryTimer: ReturnType<typeof setTimeout> | undefined
  private recording = true
  private closed = false
  private started = false

  /** Positions in the recording, counted in samples. */
  private recorded = 0
  private lastRequest = 0
  private restSince = 0
  /** Requests that are still due for the current rest. */
  private restRequests = 0

  private silent = 0
  private failures = 0
  private failingSince = 0
  private timeouts = 0

  constructor(private readonly ports: TranscriberPorts) {}

  /** Starts asking. The first request holds no audio and only loads the model. */
  start(): void {
    if (this.closed || this.started) return
    this.started = true
    this.failingSince = Date.now()
    void this.send(new Int16Array(0), false)
  }

  push(pcm: Int16Array, loudness: number): void {
    if (!this.recording || this.closed) return
    this.audio.push(pcm)
    this.recorded += pcm.length
    if (this.loud.push(loudness)) {
      this.restSince = this.recorded
      this.restRequests = 2
    }
    if (this.audio.length > samples(TIMING.unconfirmed)) this.fail('behind')
    else this.continue()
  }

  /** The recording is over. What is left is still recognized. */
  finish(): void {
    if (!this.recording || this.closed) return
    this.recording = false
    this.failingSince = Date.now()
    this.continue()
  }

  /** Throws away what is not recognized yet. */
  cancel(): void {
    this.closed = true
    this.request?.abort()
    clearTimeout(this.retryTimer)
    this.audio.clear()
  }

  /** Tries the audio that is left after a failure. */
  retry(): void {
    if (!this.closed || this.audio.length === 0) return
    this.closed = false
    // It may have failed while it was still waiting for its turn.
    this.started = true
    this.failures = this.timeouts = 0
    this.failingSince = Date.now()
    this.continue()
  }

  private continue(): void {
    if (!this.started || this.closed || this.request || this.retryTimer !== undefined) return
    if (!this.recording && this.audio.length === 0) this.end(this.ports.onDone)
    else if (!this.recording || this.isDue()) this.sendNext()
  }

  private isDue(): boolean {
    if (this.audio.length === 0) return false
    const rest = this.recorded - this.restSince
    const due = [0, TIMING.restAgain, TIMING.rest][this.restRequests]
    if (due > 0 && rest >= samples(due)) {
      this.restRequests--
      return true
    }
    return this.recorded - this.lastRequest >= samples(TIMING.interval)
  }

  private sendNext(): void {
    // A callback may have ended the recording and asked already.
    if (this.request) return
    const part = this.audio.first(samples(TIMING.request))
    this.lastRequest = this.recorded
    void this.send(part, !this.recording && part.length === this.audio.length)
  }

  private async send(part: Int16Array<ArrayBuffer>, final: boolean): Promise<void> {
    const request = new AbortController()
    this.request = request
    const limit = setTimeout(() => request.abort(), TIMING.answer)
    let answer: Recognized | RecognitionError
    try {
      answer = await this.ports.recognize(part, final, request.signal)
    } catch (error) {
      const problem = request.signal.aborted ? 'tooSlow' : 'again'
      answer = error instanceof RecognitionError ? error : new RecognitionError(problem)
    } finally {
      clearTimeout(limit)
    }
    // Cancelled, or given up in the meantime: this answer no longer counts.
    if (this.closed || this.request !== request) return
    this.request = null
    // The time to load the model does not count as failing.
    if (part.length === 0) this.failingSince = Date.now()
    if (answer instanceof RecognitionError) this.afterProblem(answer, part.length === 0)
    else this.afterAnswer(answer, part, final)
  }

  private afterAnswer(answer: Recognized, part: Int16Array, final: boolean): void {
    if (part.length === 0) {
      this.continue()
      return
    }

    const confirmed = final ? part.length : Math.min(answer.samples, part.length)
    this.timeouts = 0
    if (this.recording || confirmed > 0) {
      this.failures = 0
      this.failingSince = Date.now()
    }
    this.audio.drop(confirmed)
    this.silent = answer.speech ? 0 : this.silent + confirmed
    // Everything up to the rest is done, so the second request for it is not needed.
    if (this.recorded - this.audio.length >= this.restSince) this.restRequests = 0
    if (answer.text) this.ports.onText(answer.text)
    if (answer.incomplete) this.ports.onIncomplete()
    if (this.closed) return
    if (this.recording && this.silent >= samples(TIMING.silence)) this.ports.onSilence()

    if (confirmed > 0 && this.audio.length >= samples(TIMING.backlog)) this.sendNext()
    // At the end, the server confirms everything. Without progress, waiting is better than asking in a loop.
    else if (!this.recording && confirmed === 0) this.afterProblem(new RecognitionError('again'), false)
    else this.continue()
  }

  private afterProblem({ problem, wait }: RecognitionError, warmUp: boolean): void {
    if (!warmUp) this.timeouts = problem === 'tooSlow' ? this.timeouts + 1 : 0
    const failure = this.failureAfter(problem, warmUp)
    if (failure) this.fail(failure)
    // Loading the model ahead is only a favour, the audio decides.
    else if (warmUp) this.continue()
    else this.retryLater(wait)
  }

  private failureAfter(problem: RequestProblem, warmUp: boolean): Failure | null {
    if (problem === 'off' || problem === 'signedOut') return problem
    if (warmUp) return null
    if (problem === 'refused') return 'failed'
    if (this.timeouts > 0) return this.timeouts >= 2 ? 'tooSlow' : null
    const outOfPatience = !this.recording && Date.now() - this.failingSince > TIMING.patience
    return outOfPatience ? 'failed' : null
  }

  private retryLater(wait: number): void {
    const delay = Math.max(wait, Math.min(8_000, 1_000 * 2 ** this.failures++))
    this.retryTimer = setTimeout(() => {
      this.retryTimer = undefined
      if (!this.closed) this.sendNext()
    }, delay)
  }

  private fail(failure: Failure): void {
    this.recording = false
    this.end(() => this.ports.onFailure(failure))
  }

  /** After a failure, the audio stays for another attempt. */
  private end(report: () => void): void {
    this.closed = true
    this.request?.abort()
    this.request = null
    clearTimeout(this.retryTimer)
    this.retryTimer = undefined
    report()
  }
}

class AudioQueue {
  private parts: Int16Array[] = []
  length = 0

  push(part: Int16Array): void {
    if (part.length === 0) return
    this.parts.push(part)
    this.length += part.length
  }

  first(count: number): Int16Array<ArrayBuffer> {
    const joined = new Int16Array(Math.min(count, this.length))
    let filled = 0
    for (const part of this.parts) {
      if (filled === joined.length) break
      const taken = part.subarray(0, joined.length - filled)
      joined.set(taken, filled)
      filled += taken.length
    }
    return joined
  }

  drop(count: number): void {
    let left = Math.min(count, this.length)
    this.length -= left
    while (left > 0) {
      const part = this.parts[0]
      if (part.length > left) {
        this.parts[0] = part.slice(left)
        return
      }
      this.parts.shift()
      left -= part.length
    }
  }

  clear(): void {
    this.parts = []
    this.length = 0
  }
}

/**
 * Tells sound from rest, relative to the noise of the room. It only decides
 * when to ask: what was said is the server's decision alone.
 */
class LoudnessGate {
  private floor = 0.005

  push(loudness: number): boolean {
    const loud = loudness > this.floor * 2.5 + 0.003
    // Follows a quieter room at once and a louder one within seconds.
    this.floor = loudness < this.floor ? loudness : this.floor + (loudness - this.floor) * 0.002
    return loud
  }
}
