import { parseGpx } from './parse'

self.onmessage = async ({ data }: MessageEvent<File>) => {
  self.postMessage(await parseGpx(data))
}
