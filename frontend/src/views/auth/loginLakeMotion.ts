// Coordinates in the square lake illustration. The mountains and the sky are
// static CSS artwork. Only the transparent water and boat layer is repainted.
export const lakeSize = 1254
type Context = CanvasRenderingContext2D
type Point = [number, number]
const tau = 2 * Math.PI
const pitch = 0.17
const orbit = tau / 44

function buffer(width: number, height: number) {
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  return canvas.getContext('2d')!
}

// Project the folded paper faces so the bow turns along the course, including
// the two end-on views. The same drawing supplies the reflection below.
function paperBoat(ctx: Context, angle: number, roll: number, elevation: number) {
  const c = Math.cos(angle)
  const s = Math.sin(angle)
  const project = (x: number, z: number, height: number): Point =>
    [x * c - z * s, (x * s + z * c) * elevation - height]

  function fold(points: Point[], light: string, shade: string) {
    const gradient = ctx.createLinearGradient(...points[0], ...points[2])
    gradient.addColorStop(0, light)
    gradient.addColorStop(1, shade)
    ctx.fillStyle = gradient
    ctx.beginPath()
    for (const p of points) ctx.lineTo(...p)
    ctx.closePath()
    ctx.fill()
    ctx.stroke()
  }

  ctx.clearRect(0, 0, ctx.canvas.width, ctx.canvas.height)
  ctx.save()
  ctx.scale(2, 2)
  ctx.translate(80, 174)
  ctx.rotate(roll)
  ctx.strokeStyle = 'rgba(255,255,244,.52)'
  ctx.lineWidth = 0.7
  const rim = [project(-66, 0, 33), project(-12, -31, 22), project(66, 0, 35), project(-12, 31, 22)]
  const keel = [project(-47, 0, 0), project(-10, -14, 0), project(47, 0, 0), project(-10, 14, 0)]
  fold(rim, '#f0ebdc', '#a6a493')

  const sail = [project(-40, 0, 25), project(-14, -18, 19), project(46, 0, 49), project(-14, 18, 19)]
  const tip = project(18, 0, 159)
  for (let i = 0; i < 4; i++) {
    const a = sail[i], b = sail[(i + 1) % 4]
    const area = (b[0] - a[0]) * (tip[1] - a[1]) - (b[1] - a[1]) * (tip[0] - a[0])
    if (area <= 0) continue
    const sunlit = a[1] > b[1]
    // Shade along the crease, with a slim highlight on the folded edge.
    if (sunlit) fold([tip, b, a], '#ffffff', '#f7f4e9')
    else fold([b, tip, a], '#c4bdac', '#fffef6')
  }
  for (let i = 0; i < 4; i++) {
    const next = (i + 1) % 4
    if (rim[i][0] <= rim[next][0]) continue
    const outer = rim[next], inner = rim[i]
    fold([outer, inner, keel[i], keel[next]], '#fffcf1', i % 2 ? '#d4d1c1' : '#a3a99a')
    fold([keel[next], inner, keel[i]], '#aaa990aa', '#66746344')
  }
  ctx.restore()
}

// A soft dark trough and a narrow bright crest. Reuse the same brush at
// different depths instead of creating hundreds of gradients per frame.
function waveBrush() {
  const brush = buffer(192, 10)
  brush.scale(96, 3)
  for (const [y, color] of [[2.1, '#065039'], [1.1, '#ffffed']] as const) {
    brush.globalAlpha = y > 2 ? 0.4 : 1
    const fade = brush.createRadialGradient(1, y, 0, 1, y, 1)
    fade.addColorStop(0, color)
    fade.addColorStop(1, color + '00')
    brush.fillStyle = fade
    brush.fillRect(0, y - 1, 2, 2)
  }
  return brush.canvas
}

function current(ctx: Context, brush: HTMLCanvasElement, time: number) {
  // Scattered wavelets drift with the current. The closer ones travel faster
  // and catch wider streaks of light than those near the far shore.
  for (let i = 0; i < 520; i++) {
    const depth = (i * 0.618034 + time * 0.021) % 1
    const phase = time * (0.85 + i % 7 * 0.13) + i * 11.9
    const x = (i * 379.8 + time * (11 + i % 11)) % 1770 - 255
    const y = 676 + 530 * depth * depth + Math.sin(phase) * 1.2
    const size = 0.36 + 0.86 * depth * depth
    const glow = (1 + Math.sin(phase)) * 0.5
    const broad = i % 4 === 0
    const width = (34 + i % 8 * 14) * size * (0.65 + glow)
    const sunPath = 610 - 240 * Math.sin(depth * depth * Math.PI)
    const light = Math.exp(-Math.pow((x - sunPath) / 210, 2))
    ctx.globalAlpha = (broad ? 0.14 : 0.34 + 0.52 * light) * glow * glow * Math.min(1, depth * 4)
    ctx.drawImage(brush, x - width / 2, y, width, (broad ? 26 : 8) * size)
    if (!broad && glow > 0.4) {
      ctx.globalAlpha *= glow - 0.4
      ctx.drawImage(brush, x + Math.cos(phase) * width * 0.35, y + 5 * size, width * 0.52, 5 * size)
    }
  }
  ctx.globalAlpha = 1
}

function position(angle: number): Point {
  return [726 + 170 * Math.sin(angle), 889 - 170 * pitch * Math.cos(angle)]
}

function wake(ctx: Context, time: number) {
  // Ripples stay where they were emitted as the boat glides away.
  for (let i = 0; i < 5; i++) {
    const age = (time / 5 + i / 5) % 1
    const [x, y] = position((time - age * 5) * orbit)
    const radius = 56 + age * 169
    ctx.globalAlpha = Math.sin(age * Math.PI) * (1 - age) * 1.2
    ctx.lineWidth = 2.1 - age
    const fade = ctx.createLinearGradient(x - radius, y, x + radius, y)
    fade.addColorStop(0, '#ffffef00')
    fade.addColorStop(0.18, '#fffde8')
    fade.addColorStop(0.62, '#f4ffe870')
    fade.addColorStop(0.87, '#f4ffe8ac')
    fade.addColorStop(1, '#efffe800')
    ctx.strokeStyle = fade
    ctx.beginPath()
    ctx.ellipse(x, y, radius, radius * 0.105, 0, 0, tau)
    ctx.stroke()
  }
  ctx.globalAlpha = 1
}

function reflection(ctx: Context, boat: HTMLCanvasElement, time: number) {
  // Sample progressively more broken horizontal strips away from the hull.
  for (let y = -10; y < 154; y++) {
    const wave = Math.sin(y * 0.43 - time * 3) + Math.sin(y * 1.63 + time * 2.2) * 0.6
    const offset = wave * (2 + y * 0.042)
    const sourceY = 174 - y * 1.04 + wave * 2
    ctx.globalAlpha = (0.58 + 0.17 * Math.sin(y * 1.22 - time * 2)) * (1 - y / 250)
    ctx.drawImage(boat, 0, sourceY * 2, 320, 2, -80 + offset, y, 160, 1.1)
  }
  ctx.globalAlpha = 1
}

export function createLakeRenderer(ctx: Context) {
  const brush = waveBrush()
  const boat = buffer(320, 388)
  const water = new Path2D(
    'M415 679 L674 668 L547 695 L801 710 L795 716 L1006 728 L987 738 L1254 752 ' +
    'V982 Q1190 990 1090 1045 Q954 1055 839 1135 L603 1205 L437 1153 L365 1138 ' +
    'L273 1082 L153 1034 Q70 978 0 961 V948 L146 868 L472 807 L493 799 L425 774 ' +
    'L612 748 L541 729 Z'
  )
  return (time: number) => {
    const angle = time * orbit
    const [x, y] = position(angle)
    const scale = 1 + (y - 862) / 600
    const waterline = y + 1.6 * Math.sin(time * 2.2)
    const roll = 0.018 * Math.sin(time * 1.8) + 0.008 * Math.sin(time * 3.1)
    ctx.clearRect(0, 660, lakeSize, lakeSize - 660)
    ctx.save()
    ctx.clip(water)
    current(ctx, brush, time)
    ctx.restore()

    ctx.save()
    ctx.translate(x, waterline)
    ctx.scale(scale, scale)
    ctx.save()
    ctx.scale(1, pitch)
    ctx.rotate(angle)
    ctx.scale(1, 0.67)
    const shadow = ctx.createRadialGradient(0, 0, 0, 0, 0, 82)
    shadow.addColorStop(0, '#103d32ce')
    shadow.addColorStop(1, '#103d3200')
    ctx.fillStyle = shadow
    ctx.fillRect(-82, -82, 164, 164)
    ctx.restore()

    // Reflect the viewing angle as well as the drawing so the keel meets the water.
    paperBoat(boat, angle, -roll, -pitch)
    reflection(ctx, boat.canvas, time)
    ctx.restore()
    wake(ctx, time)
    ctx.save()
    ctx.translate(x, waterline)
    ctx.scale(scale, scale)
    paperBoat(boat, angle, roll, pitch)
    ctx.drawImage(boat.canvas, -80, -174, 160, 194)
    ctx.restore()
  }
}
