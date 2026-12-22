// Only the render projection changes. Message text, citations and cell values remain untouched.
function cells(s: string): string[] {
  const parts: string[] = []
  let start = 0
  let escaped = false
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '|' && !escaped) {
      parts.push(s.slice(start, i).trim())
      start = i + 1
    }
    escaped = s[i] === '\\' && !escaped
  }
  if (!start) return []
  if (parts[0] === '') parts.shift()
  if (start < s.length) parts.push(s.slice(start).trim())
  return parts
}

const prefix = /^(?: {0,3}>[ \t]?)* {0,3}/
const fences = /^([~\x60]{3,})(.*)$/
const separator = /^:?-+:?$/
export function repairChatTables(text: string, streaming = false): string {
  if (!text.includes('|') || !text.includes('-')) return text
  const lines = text.split('\n')
  let fence = '', raw = '', changed = false
  let previous = '', depth = 0
  for (let i = 0; i < lines.length; ++i) {
    const lead = lines[i].match(prefix)![0]
    const level = lead.split('>').length - 1
    const line = lines[i].slice(lead.length).trimEnd()
    const header = depth === level ? previous : ''
    previous = ''
    depth = level
    if (raw) {
      if (line.toLowerCase().includes(raw)) raw = ''
      continue
    }
    if (fence) {
      if (line.startsWith(fence) && [...line].every(c => c === fence[0])) fence = ''
      continue
    }
    const block = line.match(fences)
    if (block) {
      if ([...block[1]].every(c => c === block[1][0])) fence = block[1]
      continue
    }
    const html = line.match(/^<(pre|script|style|textarea|code)(?:\s|>)/i)
    if (html || line.startsWith('<!--')) {
      const end = html ? '</' + html[1].toLowerCase() + '>' : '-->'
      if (!line.toLowerCase().includes(end)) raw = end
      continue
    }
    if (!line.includes('|') || /^[ \t]/.test(line)) continue
    previous = line
    if (!header || !/^[|: \t-]+$/.test(line) || !line.includes('-')) continue
    const div = cells(line)
    const tail = streaming && i === lines.length - 1
    if (tail && div.at(-1) === ':') div.pop()
    if (!div.length || !div.every(v => separator.test(v))) continue
    previous = ''
    const titles = cells(header)
    const n = titles.length
    if (n < 2 || n === div.length || n > 256 || !titles.some(v => /[\p{L}\p{N}]/u.test(v))) continue
    if (/^(?:#{1,6}\s|[-+*]\s|\d+[.)]\s|<)/.test(header)) continue
    // Require corroborating body rows. Never hide extra cells on ambiguous input.
    let evidence = false, conflict = false
    for (let j = i + 1; j < lines.length; j++) {
      const indent = lines[j].match(prefix)![0]
      if (indent.split('>').length - 1 !== level) break
      const row = lines[j].slice(indent.length).trimEnd()
      if (!row.includes('|') || fences.test(row) || /^[ \t]/.test(row)) break
      const cols = cells(row)
      if (cols.length > n || (cols.length < n && !(streaming && j === lines.length - 1))) {
        conflict = true
        break
      }
      if (cols.length === n) evidence = true
    }
    if (conflict || (!evidence && !(streaming && (tail || i >= lines.length - 3)))) continue
    if (!evidence && !(header.startsWith('|') && line.startsWith('|')) && div.length < 2) continue
    lines[i] = lead + '|' + Array.from({ length: n }, (_, k) => div[k] || '---').join('|') + '|' +
      (lines[i].endsWith('\r') ? '\r' : '')
    changed = true
  }
  return changed ? lines.join('\n') : text
}
