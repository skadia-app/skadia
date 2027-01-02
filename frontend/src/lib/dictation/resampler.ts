/** What the speech model takes: 16 kHz, mono, 16 bits. */
export const SAMPLE_RATE = 16_000

/** Zero crossings of the filter on each side. More is steeper and slower. */
const CROSSINGS = 16
/** Steps of the filter table between two input samples. */
const STEPS = 256

/**
 * Brings the audio of the microphone to 16 kHz. Browsers differ in the rates
 * they can record with, and some refuse a fixed one. The low-pass keeps
 * frequencies above 8 kHz from coming back as noise in the speech.
 */
export class Resampler {
  private readonly ratio: number
  private readonly half: number
  private readonly filter: Float32Array
  private input: Float32Array
  private position: number

  constructor(inputRate: number) {
    this.ratio = inputRate / SAMPLE_RATE
    const cutoff = Math.min(1, 1 / this.ratio) * 0.95
    this.half = Math.ceil(CROSSINGS / cutoff)
    this.filter = new Float32Array(this.half * STEPS + 1)
    for (let i = 0; i < this.filter.length; i++) {
      const x = i / STEPS
      const sinc = x === 0 ? 1 : Math.sin(Math.PI * cutoff * x) / (Math.PI * cutoff * x)
      this.filter[i] = cutoff * sinc * (0.5 + 0.5 * Math.cos((Math.PI * x) / this.half))
    }
    this.input = new Float32Array(this.half)
    this.position = this.half
  }

  push(block: Float32Array): Int16Array {
    const input = new Float32Array(this.input.length + block.length)
    input.set(this.input)
    input.set(block, this.input.length)

    const count = Math.max(0, Math.ceil((input.length - this.half - this.position) / this.ratio))
    const output = new Int16Array(count)
    for (let i = 0; i < count; i++) {
      output[i] = Math.round(Math.max(-1, Math.min(1, this.sampleAt(input, this.position))) * 32767)
      this.position += this.ratio
    }

    const done = Math.max(0, Math.min(input.length, Math.floor(this.position) - this.half))
    this.input = input.slice(done)
    this.position -= done
    return output
  }

  private sampleAt(input: Float32Array, position: number): number {
    const first = Math.ceil(position - this.half)
    const last = Math.min(input.length - 1, Math.floor(position + this.half))
    let sum = 0
    for (let i = first; i <= last; i++) {
      sum += input[i] * this.filter[Math.round(Math.abs(i - position) * STEPS)]
    }
    return sum
  }
}
