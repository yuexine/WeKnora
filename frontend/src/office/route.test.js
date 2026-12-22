import { test } from 'node:test'
import assert from 'node:assert/strict'
import { routeOffice } from './route.js'
const origin = 'https://example.org'
const path = '/api/v1/knowledge-chat/sample'
function route(query, extra = {}, url = path) {
  const data = {agent_id: 'builtin-quick-answer', query, ...extra}
  return routeOffice(url, {method: 'POST', body: JSON.stringify(data)}, origin)
}
test('only explicit exports switch the current quick-answer turn', () => {
  for (const query of ['请制作一份幻灯片', '导出 Word', '生成 Excel 表格', 'export a PDF']) {
    const [url, opts] = route(query)
    assert.equal(url, origin+'/api/v1/agent-chat/sample')
    assert.deepEqual(JSON.parse(opts.body), {query, agent_id:'builtin-smart-reasoning', agent_enabled:true})
  }
})
test('keep general questions, other agents, shared agents and external URLs untouched', () => {
  for (const q of ['如何生成 Excel？', '不要生成任何PDF', '请阅读 PDF', '什么是 Word？']) {
    assert.equal(route(q), null)
  }
  assert.equal(route('导出 Word', {agent_source_tenant_id: 42}), null)
  assert.equal(route('导出 Word', {agent_id:'another'}), null)
  assert.equal(route('导出 Word', {}, 'https://example.net'+path), null)
})
