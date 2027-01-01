// Runs in the audio thread. Plain JavaScript, because the browser loads this
// file as it is. Collects the blocks of 128 frames, so that fewer messages are sent.
const FRAMES = 1024

class Recorder extends AudioWorkletProcessor {
  constructor() {
    super()
    this.block = new Float32Array(FRAMES)
    this.filled = 0
  }

  process([input]) {
    const samples = input[0]
    if (!samples) return true
    for (let i = 0; i < samples.length; i++) {
      this.block[this.filled++] = samples[i]
      if (this.filled < FRAMES) continue
      this.port.postMessage(this.block, [this.block.buffer])
      this.block = new Float32Array(FRAMES)
      this.filled = 0
    }
    return true
  }
}

registerProcessor('skadia-recorder', Recorder)
