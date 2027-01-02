import earcut from 'earcut'
import type { CustomLayerInterface, CustomRenderMethodInput, Map as MaplibreMap } from 'maplibre-gl'

type Point = [number, number]

/** Below the lines to cut: keeps what the map has drawn so far. */
const CUTOUT_BACKDROP_LAYER = 'zone-cutout-backdrop'
/** Above the lines to cut: brings the kept picture back inside the zones, under a light gray veil. */
export const CUTOUT_LAYER = 'zone-cutout'

const VERTEX_SHADER = `#version 300 es
in vec4 a_position;
void main() { gl_Position = a_position; }`

// The veil is part of the same step, so zones that overlap are not darker there. It also takes
// half of the color: on a picture that is as bright as the veil, mixing in gray alone shows nothing.
const FRAGMENT_SHADER = `#version 300 es
precision highp float;
uniform sampler2D u_backdrop;
out vec4 color;
void main() {
  vec4 kept = texelFetch(u_backdrop, ivec2(gl_FragCoord.xy), 0);
  vec3 pale = mix(kept.rgb, vec3(dot(kept.rgb, vec3(0.299, 0.587, 0.114))), 0.5);
  color = vec4(mix(pale, vec3(0.32) * kept.a, 0.2), kept.a);
}`

/** Position on the unit square of the map projection. */
function mercator([lng, lat]: Point): Point {
  const sin = Math.sin((lat * Math.PI) / 180)
  return [lng / 360 + 0.5, 0.5 - Math.log((1 + sin) / (1 - sin)) / (4 * Math.PI)]
}

/** The corners of the triangles that fill the rings, two numbers each. Rings are simple, open or closed. */
export function cutoutTriangles(rings: readonly Point[][]): number[] {
  return rings.flatMap(ring => {
    const flat = ring.flatMap(mercator)
    return earcut(flat).flatMap(corner => [flat[2 * corner]!, flat[2 * corner + 1]!])
  })
}

/**
 * Calculated here in double precision: on the graphics card the zone would jitter at close range.
 * The depth is left out, a flat zone is never cut off by the near or far plane.
 */
export function clipPositions(corners: readonly number[], matrix: ArrayLike<number>): Float32Array<ArrayBuffer> {
  const positions = new Float32Array(corners.length * 2)
  for (let i = 0; i < corners.length; i += 2) {
    const x = corners[i]!
    const y = corners[i + 1]!
    positions[2 * i] = matrix[0]! * x + matrix[4]! * y + matrix[12]!
    positions[2 * i + 1] = matrix[1]! * x + matrix[5]! * y + matrix[13]!
    positions[2 * i + 3] = matrix[3]! * x + matrix[7]! * y + matrix[15]!
  }
  return positions
}

function compile(gl: WebGL2RenderingContext, type: number, source: string) {
  const shader = gl.createShader(type)!
  gl.shaderSource(shader, source)
  gl.compileShader(shader)
  return shader
}

interface Resources {
  texture: WebGLTexture
  width: number
  height: number
  program: WebGLProgram
  vertexArray: WebGLVertexArrayObject
  buffer: WebGLBuffer
}

function createResources(gl: WebGL2RenderingContext): Resources {
  const texture = gl.createTexture()
  gl.bindTexture(gl.TEXTURE_2D, texture)
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.NEAREST)
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.NEAREST)
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE)
  gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE)

  const program = gl.createProgram()
  const shaders = [compile(gl, gl.VERTEX_SHADER, VERTEX_SHADER), compile(gl, gl.FRAGMENT_SHADER, FRAGMENT_SHADER)]
  for (const shader of shaders) gl.attachShader(program, shader)
  gl.linkProgram(program)
  for (const shader of shaders) gl.deleteShader(shader)

  const vertexArray = gl.createVertexArray()
  const buffer = gl.createBuffer()
  const position = gl.getAttribLocation(program, 'a_position')
  gl.bindVertexArray(vertexArray)
  gl.bindBuffer(gl.ARRAY_BUFFER, buffer)
  gl.enableVertexAttribArray(position)
  gl.vertexAttribPointer(position, 4, gl.FLOAT, false, 0, 0)
  gl.bindVertexArray(null)
  return { texture, width: 0, height: 0, program, vertexArray, buffer }
}

export interface ZoneCutout {
  /**
   * Puts both layers around the layer with the lines to cut, if the map has it already, and
   * below the other named layer. Lines that come later belong directly before CUTOUT_LAYER.
   * Call it for each new style: the map keeps these layers, but below the new base map.
   */
  addTo: (map: MaplibreMap, neighbors: { lines: string; above: string }) => void
  /** Replaces the zones; the map shows it with the next frame. */
  setZones: (rings: readonly Point[][]) => void
}

/**
 * Hides lines inside zones without touching their data: the map keeps its picture before it
 * draws them and puts it back inside the zones afterwards. So the gap follows a zone at once.
 */
export function createZoneCutout(): ZoneCutout {
  let corners: number[] = []
  let shownOn: MaplibreMap | null = null
  let resources: Resources | null = null

  function release(gl: WebGL2RenderingContext) {
    if (!resources) return
    gl.deleteTexture(resources.texture)
    gl.deleteProgram(resources.program)
    gl.deleteVertexArray(resources.vertexArray)
    gl.deleteBuffer(resources.buffer)
    resources = null
  }

  const backdrop: CustomLayerInterface = {
    id: CUTOUT_BACKDROP_LAYER,
    type: 'custom',
    onAdd(_map, context) {
      // A style that is replaced as a whole does not call onRemove.
      release(context as WebGL2RenderingContext)
      resources = createResources(context as WebGL2RenderingContext)
    },
    onRemove(_map, context) {
      release(context as WebGL2RenderingContext)
    },
    render(context) {
      const gl = context as WebGL2RenderingContext
      if (!resources || !corners.length) return
      const { drawingBufferWidth: width, drawingBufferHeight: height } = gl
      gl.activeTexture(gl.TEXTURE0)
      gl.bindTexture(gl.TEXTURE_2D, resources.texture)
      if (width === resources.width && height === resources.height) {
        gl.copyTexSubImage2D(gl.TEXTURE_2D, 0, 0, 0, 0, 0, width, height)
        return
      }
      gl.copyTexImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 0, 0, width, height, 0)
      Object.assign(resources, { width, height })
    },
  }

  const cutout: CustomLayerInterface = {
    id: CUTOUT_LAYER,
    type: 'custom',
    render(context, { defaultProjectionData }: CustomRenderMethodInput) {
      const gl = context as WebGL2RenderingContext
      if (!resources?.width || !corners.length) return
      // biome-ignore lint/correctness/useHookAtTopLevel: a WebGL call, not a React hook
      gl.useProgram(resources.program)
      gl.activeTexture(gl.TEXTURE0)
      gl.bindTexture(gl.TEXTURE_2D, resources.texture)
      gl.bindVertexArray(resources.vertexArray)
      gl.bindBuffer(gl.ARRAY_BUFFER, resources.buffer)
      gl.bufferData(gl.ARRAY_BUFFER, clipPositions(corners, defaultProjectionData.mainMatrix), gl.DYNAMIC_DRAW)
      gl.disable(gl.BLEND)
      gl.disable(gl.DEPTH_TEST)
      gl.disable(gl.CULL_FACE)
      gl.drawArrays(gl.TRIANGLES, 0, corners.length / 2)
      gl.bindVertexArray(null)
    },
  }

  return {
    addTo(map, { lines, above }) {
      shownOn = map
      const before = (...ids: string[]) => ids.find(id => map.getLayer(id))
      const put = (layer: CustomLayerInterface, next: string | undefined) => {
        if (map.getLayer(layer.id)) map.moveLayer(layer.id, next)
        else map.addLayer(layer, next)
      }
      put(cutout, before(above))
      put(backdrop, before(lines, CUTOUT_LAYER))
    },
    setZones(rings) {
      corners = cutoutTriangles(rings)
      shownOn?.triggerRepaint()
    },
  }
}
