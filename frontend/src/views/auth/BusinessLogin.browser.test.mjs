// Uses the same opt-in local browser as office/export.browser.test.mjs.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createServer } from 'vite'

const chrome = process.env.BROWSERSKILL_TEST_CHROMIUM
const playwright = process.env.BROWSERSKILL_TEST_PLAYWRIGHT

test('business login keeps the light brand, auth contract and invite registration', {
  skip: !chrome || !playwright, timeout: 90000,
}, async () => {
  const { chromium } = await import(pathToFileURL(playwright).href)
  const server = await createServer({
    root: fileURLToPath(new URL('../../../', import.meta.url)),
    cacheDir: 'node_modules/.vite-login-test',
    server: { host: '127.0.0.1', port: 0, hmr: false },
  })
  let browser
  try {
    await server.listen()
    const origin = 'http://127.0.0.1:' + server.httpServer.address().port
    browser = await chromium.launch({ executablePath: chrome, headless: true })
    const page = await browser.newPage({ viewport: { width: 360, height: 740 }, reducedMotion: 'reduce' })
    await page.addInitScript(() => {
      localStorage.setItem('WeKnora_anon_theme', 'dark')
      localStorage.setItem('locale', 'zh-CN')
    })
    const logins = []
    await page.route('**/*', route => {
      const request = route.request()
      const { origin: from, pathname } = new URL(request.url())
      if (from !== origin) return route.abort()
      if (!pathname.startsWith('/api/')) return route.continue()
      switch (pathname) {
        case '/api/v1/branding':
          return route.fulfill({ json: {
            system_name: 'Test', logo: '/favicon.ico', logo_dark: '/dark.ico', revision: '1',
          } })
        case '/api/v1/auth/config':
          return route.fulfill({ json: { success: true, registration_mode: 'invite_register' } })
        case '/api/v1/auth/oidc/config':
          return route.fulfill({ json: { success: true, enabled: true, provider_display_name: 'Test SSO' } })
        case '/api/v1/auth/invitations/lookup':
          return route.fulfill({ json: { success: true, data: { tenant_name: 'Test workspace' } } })
        case '/api/v1/auth/login':
          logins.push([request.method(), request.postDataJSON()])
          return route.fulfill({ json: { success: false, message: 'Test login denied' } })
        default:
          return route.abort()
      }
    })

    await page.goto(origin + '/login')
    await page.getByRole('heading', { name: '欢迎登录' }).waitFor()
    await page.getByText(/Test SSO/).waitFor()
    assert.equal(await page.locator('.register-cta').count(), 0)
    assert.equal(await page.locator('.wk-mark img.own').getAttribute('src'), '/favicon.ico')
    assert.equal(await page.locator('.business-login').evaluate(el => getComputedStyle(el).backgroundImage), 'none')
    assert.equal(await page.locator('.paper path').first().evaluate(el => getComputedStyle(el).animationName), 'none')
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))

    const input = { email: 'viewer@example.test', password: 'test-password' }
    await page.locator('input[autocomplete=email]').fill(input.email)
    await page.locator('input[autocomplete=current-password]').fill(input.password)
    await page.locator('.submit-button').click()
    await page.getByText('Test login denied').waitFor()
    assert.deepEqual(logins, [['POST', input]])

    await page.goto(origin + '/register?token=fixture')
    await page.locator('input[autocomplete=new-password]').first().waitFor()
    assert.match(await page.locator('.invite-banner').innerText(), /Test workspace/)
    await page.locator('.link-button').click()
    await page.locator('input[autocomplete=current-password]').waitFor()
  } finally {
    await browser?.close()
    await server.close()
  }
})
