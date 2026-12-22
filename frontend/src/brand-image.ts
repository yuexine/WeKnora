import DOMPurify from 'dompurify'

// Only flattened pixels leave the browser. No original SVG, URL or filename is stored.
export async function prepareImage(file: File, icon: boolean) {
  if (file.size < 1 || file.size > 2 * 1024 * 1024) throw new Error('文件大小须在 2 MB 以内')
  if (!(icon ? /\.(png|ico)$/i : /\.(png|jpe?g|svg)$/i).test(file.name)) throw new Error('请选择支持的图片格式')
  let blob: Blob = file
  if (/\.svg$/i.test(file.name)) {
    const raw = await file.text()
    if (/<!DOCTYPE|<!ENTITY|<script\b|<foreignObject\b|\son\w+\s*=/i.test(raw)) throw new Error('请使用不含脚本的静态 SVG')
    const clean = DOMPurify.sanitize(raw, { USE_PROFILES: { svg:true }, FORBID_TAGS: ['style','image','use','foreignObject','animate','set'], FORBID_ATTR:['href','xlink:href'] })
    const svg = new DOMParser().parseFromString(clean, 'image/svg+xml').documentElement
    if (svg.localName !== 'svg') throw new Error('SVG 格式无效')
    const view = (svg.getAttribute('viewBox') || '').trim().split(/[\s,]+/).map(Number)
    const ratio = view[2] / view[3] || parseFloat(svg.getAttribute('width') || '') / parseFloat(svg.getAttribute('height') || '') || 3
    svg.setAttribute('width', String(Math.min(1024, Math.max(1, Math.round(512 * ratio)))))
    svg.setAttribute('height', String(Math.min(512, Math.max(1, Math.round(1024 / ratio)))))
    blob = new Blob([new XMLSerializer().serializeToString(svg)], { type:'image/svg+xml' })
  } else {
    const bytes = new Uint8Array(await file.slice(0, 8).arrayBuffer())
    const png = bytes[0]===137 && bytes[1]===80 && bytes[2]===78 && bytes[3]===71
    const other = icon ? bytes[0]===0 && bytes[1]===0 && bytes[2]===1 && bytes[3]===0 : bytes[0]===255 && bytes[1]===216
    if (!png && !other) throw new Error('图片内容与格式不符')
  }
  const url = URL.createObjectURL(blob)
  try {
    const img = new Image()
    img.src = url
    await img.decode().catch(() => { throw new Error('图片无法读取，请重新选择') })
    const w = img.naturalWidth, h = img.naturalHeight
    if (!w || !h || w*h > 16e6 || Math.max(w,h) > 8192) throw new Error('图片尺寸过大，请先缩小')
    if (icon && w !== h) throw new Error('浏览器图标需为正方形')
    const scale = Math.min(1, (icon ? 256 : 1024)/w, (icon ? 256 : 512)/h)
    const canvas = document.createElement('canvas')
    canvas.width = Math.max(1, Math.round(w*scale))
    canvas.height = Math.max(1, Math.round(h*scale))
    const ctx = canvas.getContext('2d')!
    ctx.drawImage(img, 0, 0, canvas.width, canvas.height)
    if (!ctx.getImageData(0,0,canvas.width,canvas.height).data.some((n,i) => i%4===3 && n>0)) throw new Error('图片为空，请改用 PNG')
    return canvas.toDataURL('image/png')
  } finally { URL.revokeObjectURL(url) }
}
