// Same-origin locations of the document viewer (pdf.js) assets.
//
// The build copies the worker, character maps, standard fonts and the
// JavaScript fallback image decoders from the installed pdfjs-dist package to
// `/assets/pdfjs/<version>/` (vite-plugins/pdfjsAssets.ts). The Content
// Security Policy only allows scripts from the own origin and no WebAssembly
// compilation, so nothing may be loaded from elsewhere and the WebAssembly
// decoders stay switched off. Kept free of DOM and Vite types: the build
// plugin imports it too.

/** Output directory of the copied assets, relative to the site root. */
export const PDFJS_ASSETS_DIR = 'assets/pdfjs'

/** File name of the copied worker. `.js` keeps the JavaScript type on every server. */
export const PDFJS_WORKER_FILE = 'pdf.worker.min.js'

/** Absolute URL path of the asset directory for one pdf.js version, with trailing slash. */
export function pdfjsAssetsBase(version: string): string {
  return `/${PDFJS_ASSETS_DIR}/${version}/`
}

/** Value for `pdfjs.GlobalWorkerOptions.workerSrc`. */
export function pdfjsWorkerSrc(version: string): string {
  return `${pdfjsAssetsBase(version)}${PDFJS_WORKER_FILE}`
}

export interface PdfjsDocumentOptions {
  cMapUrl: string
  cMapPacked: true
  standardFontDataUrl: string
  wasmUrl: string
  useWasm: false
}

/**
 * Loading options for `getDocument` (react-pdf `<Document options>`).
 *
 * `useWasm: false` makes pdf.js use its JavaScript image decoders and
 * PostScript function interpreter directly; compiling WebAssembly would need
 * a `'wasm-unsafe-eval'` script source. Without WebAssembly, embedded ICC
 * colour profiles fall back to the colour space the document names as
 * alternative.
 */
export function pdfjsDocumentOptions(version: string): PdfjsDocumentOptions {
  const base = pdfjsAssetsBase(version)
  return {
    cMapUrl: `${base}cmaps/`,
    cMapPacked: true,
    standardFontDataUrl: `${base}standard_fonts/`,
    wasmUrl: `${base}wasm/`,
    useWasm: false,
  }
}
