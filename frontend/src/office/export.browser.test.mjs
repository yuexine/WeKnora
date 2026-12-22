// Uses the same opt-in Chrome and Playwright paths as BrowserTaskPreview.browser.test.mjs.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createServer } from 'vite'
import JSZip from 'jszip'

const chrome = process.env.BROWSERSKILL_TEST_CHROMIUM
const playwright = process.env.BROWSERSKILL_TEST_PLAYWRIGHT
test('streaming and history keep all five columns in Word and preserve the chat scope', {
  skip: !chrome || !playwright, timeout: 60000,
}, async () => {
  const { chromium } = await import(pathToFileURL(playwright).href)
  const server = await createServer({
    root: fileURLToPath(new URL('../../', import.meta.url)), configFile: false,
    resolve: { alias: { '@': fileURLToPath(new URL('../', import.meta.url)) } },
    cacheDir: 'node_modules/.vite-office-test', optimizeDeps: { noDiscovery: true, include: ['docx', 'marked', 'marked-katex-extension'] },
    server: { host: '127.0.0.1', port: 0, hmr: false },
    plugins: [{
      name: 'local-chat-fixture',
      configureServer(vite) {
        vite.middlewares.use('/platform/chat/sample', (req, res) => {
          res.setHeader('Content-Type', 'text/html; charset=utf-8')
          res.end(`<div class="bot_msg"><div class="content-wrapper"><div class="ai-markdown-template"></div></div>
            <div class="answer-toolbar"></div></div>
            <script type="module">
            import '/src/office/word.js'
            import { createChatMarkdownRenderer, renderChatMarkdown } from '/src/utils/chatMarkdownRenderer.ts'
            window.draw = (markdown, streaming) => {
              document.querySelector('.ai-markdown-template').innerHTML = renderChatMarkdown(markdown, {
                streaming, renderer: createChatMarkdownRenderer(), sanitizeHtml: v => v, escapeMarkdown: v => v
              })
            }
            </script>`)
        })
      },
    }],
  })
  let browser
  try {
    await server.listen()
    const origin = 'http://127.0.0.1:' + server.httpServer.address().port
    browser = await chromium.launch({ executablePath: chrome, headless: true })
    const page = await browser.newPage()
    const calls = []
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      if (url.origin !== origin) return route.abort()
      if (!url.pathname.startsWith('/api/')) return route.continue()
      calls.push([url.pathname, route.request().postDataJSON()])
      return route.fulfill({ json: {} })
    })
    const sample = '| Name | A | B | C | Total |\n|---|---|---|---|\n| red | 2 | 3 | 4 | 9 |\n| blue | 4 | 5 | 6 | 15 |'
    for (const streaming of [true, false]) {
      await page.goto(origin + '/platform/chat/sample')
      await page.waitForFunction(() => typeof window.draw === 'function', null, { timeout: 10000 })
      await page.evaluate(([md, live]) => {
        if (live) window.draw(md.slice(0, md.lastIndexOf('\n')), true)
        window.draw(md, live)
      }, [sample, streaming])
      assert.equal(await page.locator('table th').count(), 5)
      assert.equal(await page.locator('table td').count(), 10)
      assert.equal(await page.locator('.wk-docx').count(), 1)
    }
    const done = page.waitForEvent('download', { timeout: 12000 })
    await page.getByRole('button', { name: '下载 Word' }).click()
    const download = await done
    assert.match(download.suggestedFilename(), /\.docx$/)
    const archive = await JSZip.loadAsync(await readFile(await download.path()))
    const xml = await archive.file('word/document.xml').async('string')
    assert.equal(xml.match(/<w:tc>/g)?.length, 15)
    assert.match(xml, />15<\/w:t>/)
    await page.evaluate(async () => {
      for (const query of ['导出 Word', '如何生成 Word？']) {
        await fetch('/api/v1/knowledge-chat/sample', { method: 'POST', body: JSON.stringify({
          query, agent_id: 'builtin-quick-answer', model_id: 'automatic', knowledge_base_ids: ['sample'],
        }) })
      }
    })
    assert.deepEqual(calls.map(([url]) => url), ['/api/v1/agent-chat/sample', '/api/v1/knowledge-chat/sample'])
    assert.equal(calls[0][1].agent_id, 'builtin-smart-reasoning')
    assert.equal(calls[0][1].model_id, 'automatic')
    assert.deepEqual(calls[0][1].knowledge_base_ids, ['sample'])
  } finally {
    await browser?.close()
    await server.close()
  }
})
