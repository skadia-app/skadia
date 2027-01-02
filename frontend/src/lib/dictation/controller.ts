import { type MicrophoneHandlers, MicrophoneError, type MicrophoneProblem } from './microphone'
import { insertDictated, isWritable } from './textField'
import { type Failure, Transcriber, type TranscriberPorts } from './transcriber'

/** Loudness of the last moments, for the display. Changes too often for React. */
export class Meter {
  /** From 0 to 1, the newest last. */
  levels: number[] = []
  /** When the microphone last sent anything but zeros. */
  lastSignal = Date.now()
  private peak = 0
  private since = 0

  push(samples: number, loudness: number): void {
    if (loudness > 0.0001) this.lastSignal = Date.now()
    this.peak = Math.max(this.peak, loudness)
    this.since += samples
    if (this.since < METER_SAMPLES) return
    // In decibels, so that quiet and loud voices both move the display clearly.
    const level = (20 * Math.log10(Math.max(this.peak, 1e-6)) + 50) / 38
    this.levels = [...this.levels.slice(-METER_LENGTH), Math.max(0, Math.min(1, level))]
    this.peak = this.since = 0
  }
}
const METER_SAMPLES = 1_200
const METER_LENGTH = 80

export type Phase = 'starting' | 'recording' | 'recognizing'

/** One recording, from the press of the key until its last word is in the field. */
export interface Dictation {
  readonly id: number
  readonly field: HTMLElement
  readonly phase: Phase
  /** When the microphone was open. */
  readonly startedAt: number
  readonly meter: Meter
}

export type Notice =
  | { kind: 'microphone'; problem: MicrophoneProblem }
  | { kind: 'silence' }
  | { kind: 'off' }
  /** Words are missing in the text. */
  | { kind: 'incomplete' }
  /** The audio is still there. */
  | { kind: 'unfinished'; failure: 'tooSlow' | 'behind' | 'failed'; retry: () => void }
  /** Text that found no place in its field. */
  | { kind: 'leftover'; text: string }

export interface ControllerPorts {
  openMicrophone: (handlers: MicrophoneHandlers) => Promise<() => void>
  recognize: TranscriberPorts['recognize']
  notify: (notice: Notice) => void
}

/** How long the microphone stays open after the stop, because the key comes up with the last syllable. */
const TAIL_MS = 150

interface Entry extends Dictation {
  phase: Phase
  startedAt: number
  transcriber: Transcriber
  closeMicrophone: (() => void) | null
  inserted: boolean
  /** Words are missing in what was recognized after the stop. */
  incomplete: boolean
  leftover: string[]
  /** Settles when nothing more will come. True if all text is in the field. */
  done: Promise<boolean>
  settle: (complete: boolean) => void
}

/**
 * Holds the recordings of this tab. Only one records at a time. Earlier ones
 * may still wait for their last words, and later ones wait for them in turn.
 */
export class DictationController {
  private entries: Entry[] = []
  private snapshot: readonly Dictation[] = []
  private readonly listeners = new Set<() => void>()
  private nextId = 1

  constructor(private readonly ports: ControllerPorts) {}

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  getSnapshot = (): readonly Dictation[] => this.snapshot

  /** The recording that still listens, if any. */
  get listening(): Dictation | undefined {
    return this.entries.find(entry => entry.phase !== 'recognizing')
  }

  async start(field: HTMLElement): Promise<void> {
    this.stop()
    const earlier = this.entries.map(entry => entry.done)
    const entry = this.add(field)
    let close: () => void
    try {
      close = await this.ports.openMicrophone({
        onAudio: (pcm, loudness) => this.hear(entry, pcm, loudness),
        onLost: () => this.stop(entry),
      })
    } catch (error) {
      if (!this.entries.includes(entry)) return
      this.remove(entry, false)
      this.ports.notify({ kind: 'microphone', problem: error instanceof MicrophoneError ? error.problem : 'broken' })
      return
    }
    // Stopped or discarded while the browser was still asking for the microphone.
    if (!this.entries.includes(entry)) return close()
    entry.closeMicrophone = close
    entry.startedAt = entry.meter.lastSignal = Date.now()
    this.move(entry, 'recording')
    await Promise.all(earlier)
    entry.transcriber.start()
  }

  /** Ends listening. What was said is still recognized. */
  stop(dictation: Dictation | undefined = this.listening): void {
    const entry = this.entries.find(other => other.id === dictation?.id)
    if (!entry || entry.phase === 'recognizing') return
    if (entry.phase === 'starting') {
      // Nothing was said yet, so nothing is missing.
      this.remove(entry, true)
      return
    }
    this.move(entry, 'recognizing')
    setTimeout(() => {
      this.release(entry)
      entry.transcriber.finish()
    }, TAIL_MS)
  }

  /** Ends the recordings of a field and waits for their last words. True if all text is in the field. */
  async complete(field: HTMLElement): Promise<boolean> {
    const own = this.entries.filter(entry => entry.field === field)
    for (const entry of own) this.stop(entry)
    return (await Promise.all(own.map(entry => entry.done))).every(Boolean)
  }

  /** Throws away everything that is not in a field yet. */
  discard(): void {
    for (const entry of [...this.entries]) {
      entry.transcriber.cancel()
      this.remove(entry, false)
    }
  }

  private add(field: HTMLElement): Entry {
    let settle: (complete: boolean) => void = () => {}
    const done = new Promise<boolean>(resolve => {
      settle = resolve
    })
    const entry: Entry = {
      id: this.nextId++,
      field,
      phase: 'starting',
      startedAt: 0,
      meter: new Meter(),
      transcriber: new Transcriber({
        recognize: this.ports.recognize,
        onText: text => this.write(entry, text),
        onIncomplete: () => {
          // Whoever goes on after the notice knows about it.
          if (entry.phase === 'recognizing') entry.incomplete = true
          this.ports.notify({ kind: 'incomplete' })
        },
        onSilence: () => {
          this.ports.notify({ kind: 'silence' })
          this.stop(entry)
        },
        onDone: () => this.conclude(entry, true),
        onFailure: failure => this.giveUp(entry, failure),
      }),
      closeMicrophone: null,
      inserted: false,
      incomplete: false,
      leftover: [],
      done,
      settle,
    }
    this.entries = [...this.entries, entry]
    this.publish()
    return entry
  }

  private hear(entry: Entry, pcm: Int16Array, loudness: number): void {
    entry.meter.push(pcm.length, loudness)
    entry.transcriber.push(pcm, loudness)
    if (entry.phase === 'recording' && !isWritable(entry.field)) this.stop(entry)
  }

  private write(entry: Entry, text: string): void {
    // After the first piece without a place, the others would stand in the wrong order.
    const rest = entry.leftover.length > 0 ? text : insertDictated(entry.field, text, !entry.inserted)
    entry.inserted = true
    if (!rest) return
    entry.leftover.push(rest)
    this.stop(entry)
  }

  private conclude(entry: Entry, recognized: boolean): void {
    this.remove(entry, recognized && !entry.incomplete && entry.leftover.length === 0)
    if (entry.leftover.length > 0) this.ports.notify({ kind: 'leftover', text: entry.leftover.join(' ') })
  }

  private giveUp(entry: Entry, failure: Failure): void {
    this.conclude(entry, false)
    if (failure === 'off' || failure === 'signedOut') {
      entry.transcriber.cancel()
      if (failure === 'off') this.ports.notify({ kind: 'off' })
      return
    }
    const retry = async () => {
      const earlier = this.entries.map(other => other.done)
      // In front, because fields show the newest and that one may still listen.
      this.entries = [this.reopen(entry), ...this.entries]
      this.publish()
      await Promise.all(earlier)
      entry.transcriber.retry()
    }
    this.ports.notify({ kind: 'unfinished', failure, retry: () => void retry() })
  }

  private reopen(entry: Entry): Entry {
    entry.leftover = []
    entry.phase = 'recognizing'
    entry.done = new Promise<boolean>(resolve => {
      entry.settle = resolve
    })
    return entry
  }

  private remove(entry: Entry, complete: boolean): void {
    this.release(entry)
    this.entries = this.entries.filter(other => other !== entry)
    this.publish()
    entry.settle(complete)
  }

  private release(entry: Entry): void {
    entry.closeMicrophone?.()
    entry.closeMicrophone = null
  }

  private move(entry: Entry, phase: Phase): void {
    entry.phase = phase
    this.publish()
  }

  private publish(): void {
    this.snapshot = this.entries.map(({ id, field, phase, startedAt, meter }) => ({
      id,
      field,
      phase,
      startedAt,
      meter,
    }))
    for (const listener of this.listeners) listener()
  }
}
