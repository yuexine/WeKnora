import {test} from 'node:test'
import assert from 'node:assert/strict'
import {repairChatTables as fix} from './repairChatTables.ts'
import {createChatMarkdownRenderer, renderChatMarkdown} from './chatMarkdownRenderer.ts'
const header='| 编号 | 品名 | 单价 | 件数 | 金额 |'
const delim='|---|---|---|---|'
const sample=[header,delim,'| 1 | 蓝色水彩笔 | 3.00 | 3 | 9.00 |','| 2 | 白色画纸 | 2.50 | 5 | 12.50 |'].join('\n')
const fixed=sample.replace(delim,delim+'---|')
const render=(md:string,streaming=false)=>renderChatMarkdown(md,{streaming,renderer:createChatMarkdownRenderer(),sanitizeHtml:s=>s,escapeMarkdown:s=>s})
for(const streaming of [true,false]) test('five-column table '+(streaming?'live':'persisted'),()=>{
  const html=render('说明\n\n'+sample+'\n\n即：\n\n- **下一段**',streaming)
  assert.equal((html.match(/<th\b/g)||[]).length,5)
  assert.equal((html.match(/<td\b/g)||[]).length,10)
  assert.ok(!html.includes('|---')&&html.includes('12.50')&&html.includes('<ul>')&&html.includes('chat-markdown-table'))
})
test('every prefix after first separator through second row',()=>{
  for(let i=sample.indexOf('|---')+4;i<=sample.length;i++){
    const html=render(sample.slice(0,i),true)
    assert.equal((html.match(/<th\b/g)||[]).length,5,'offset '+i)
  }
})
test('unchanged valid table and idempotence',()=>{assert.equal(fix(sample),fixed); assert.equal(fix(fixed),fixed)})
test('code, html, prose, indented blocks',()=>{
  for(const input of ['~~~md\n'+sample+'\n~~~','\x60\x60\x60\x60\n'+sample+'\n\x60\x60\x60\x60','<pre>\n'+sample+'\n</pre>',sample.replace(/^/gm,'    '),'A | B\n---\nC | D','a | b\n|---|\nbody', 'A | B\n--|not a separator|--\n1 | 2'])assert.equal(fix(input),input)
})
test('ambiguous rows never truncate values',()=>{
  for(const input of [sample+'\n| x | y |',sample+'\n|1|2|3|4|5|6|',header+'\n'+delim])assert.equal(fix(input),input)
})
test('escaped pipe, CRLF, left/center alignment, extra delimiter and no exterior pipes',()=>{
  const input='名称\\|规格 | 量 | 金额\r\n:---|:---:\r\nA\\|B | 1 | 2'
  assert.equal(fix(input),input.replace(':---|:---:', '|:---|:---:|---|'))
  assert.equal(fix('A|B\n|---|---:|---|\n1|2'),'A|B\n|---|---:|\n1|2')
})
test('multiple and quoted tables',()=>{
  const pair=(s:string)=>s+'\n\n'+s.replace(/^/gm,'> ')
  assert.equal(fix(pair(sample)),pair(fixed))
})
test('large answer',()=>{
  const md=[header,delim,...Array(1500).fill('| 1 | A | 1 | 2 | 2 |')].join('\n')
  assert.equal(fix(md),md.replace(delim,delim+'---|'))
})
