/* global document, location */

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { build, preview } from 'vite'

const [outDir, browserPath, api, scenario, investigationId] =
  process.argv.slice(2)

async function waitFor(description, predicate) {
  const deadline = Date.now() + 35_000
  while (Date.now() < deadline) {
    const value = await predicate()
    if (value) return value
    await delay(100)
  }
  throw new Error('Timed out waiting for ' + description)
}

async function withTimeout(promise, description, timeout = 5_000) {
  const result = await Promise.race([
    promise.then((value) => ({ value })),
    delay(timeout, null, { ref: false }),
  ])
  if (!result) throw new Error('Timed out waiting for ' + description)
  return result.value
}

function connect(socketUrl) {
  const socket = new WebSocket(socketUrl)
  const opened = new Promise((resolve, reject) => {
    socket.addEventListener('open', resolve, { once: true })
    socket.addEventListener('error', reject, { once: true })
  })
  const pending = new Map()
  let sequence = 0
  socket.addEventListener('message', ({ data }) => {
    const reply = JSON.parse(data)
    const callback = pending.get(reply.id)
    if (!callback) return
    pending.delete(reply.id)
    if (reply.error) callback.reject(new Error(reply.error.message))
    else callback.resolve(reply.result)
  })
  socket.addEventListener('close', () => {
    for (const { reject } of pending.values())
      reject(new Error('Browser disconnected'))
    pending.clear()
  })
  return {
    close: () => socket.close(),
    async send(method, params) {
      await withTimeout(opened, 'Chromium debugging socket')
      assert.equal(socket.readyState, WebSocket.OPEN)
      const id = ++sequence
      const response = new Promise((resolve, reject) => {
        pending.set(id, { resolve, reject })
        socket.send(JSON.stringify({ id, method, params }))
      })
      try {
        return await withTimeout(response, method)
      } finally {
        pending.delete(id)
      }
    },
  }
}

async function inspectBrowser(browser, origin, portFile) {
  const target = await waitFor('Chromium page target', async () => {
    if (browser.exitCode !== null) throw new Error('Chromium exited at startup')
    const value = await readFile(portFile, 'utf8').catch((error) => {
      if (error.code !== 'ENOENT') throw error
      return ''
    })
    const port = value.split('\n')[0].trim()
    if (!port) return null
    const response = await fetch('http://127.0.0.1:' + port + '/json/list', {
      signal: AbortSignal.timeout(1_000),
    }).catch(() => null)
    if (!response?.ok) return null
    return (await response.json()).find((tab) => tab.type === 'page')
  })
  const browserPage = connect(target.webSocketDebuggerUrl)
  try {
    const path = investigationId
      ? '/investigations/' + investigationId + '/status'
      : '/'
    const navigation = await browserPage.send('Page.navigate', {
      url: origin + path,
    })
    assert.equal(navigation.errorText, undefined)
    return await verifyPage(async (action, ...args) => {
      const { result, exceptionDetails } = await browserPage.send(
        'Runtime.evaluate',
        {
          expression: '(' + action + ')(...' + JSON.stringify(args) + ')',
          returnByValue: true,
        },
      )
      assert.equal(exceptionDetails, undefined, result.description)
      return result.value
    })
  } finally {
    await browserPage.send('Browser.close').catch(() => {})
    browserPage.close()
  }
}

async function verifyPage(evaluate) {
  if (scenario === 'success' || scenario === 'icij') {
    const source = scenario === 'icij' ? 'icij' : 'fixture'
    const subject = scenario === 'icij' ? 'Élia Graphx-fixture' : 'Ada Fixture'
    await waitFor(source + ' in the source catalog', () =>
      evaluate(
        (code) => !!document.querySelector(`input[value="${code}"]`),
        source,
      ),
    )
    await evaluate(
      (code, displayName) => {
        const name = document.querySelector('input[name="subject-name"]')
        name.value = displayName
        name.dispatchEvent(new Event('input', { bubbles: true }))
        document.querySelector(`input[value="${code}"]`).click()
        document.querySelector('button[type="submit"]').click()
      },
      source,
      subject,
    )
    await waitFor('investigation accepted', () =>
      evaluate(() => document.body.innerText.includes('Принято в работу')),
    )
  }

  const expectedSources = {
    icij: { icij: 'Результат получен' },
    success: { fixture: 'Результат получен' },
    not_found: { fixture: 'Ничего не найдено' },
    partial: { fixture: 'Результат получен', 'fixture-e2e-failure': 'Ошибка' },
    cancelled: { fixture: 'Отменён' },
  }[scenario]
  const hasResult = ['icij', 'success', 'partial'].includes(scenario)
  const headings = { partial: '2 из 2 известных', cancelled: 'Отменено' }
  await waitFor('Vue status for ' + scenario, () =>
    evaluate(
      (sources, showResult, expectedText) => {
        const rows = Array.from(
          document.querySelectorAll('.source-status-list > li'),
        )
        const summary = document
          .getElementById('result-summary-title')
          ?.closest('section')
        return (
          rows.length === Object.keys(sources).length &&
          Object.entries(sources).every(([source, label]) =>
            rows.some(
              (row) =>
                row.querySelector('h3')?.textContent === source &&
                Array.from(row.querySelectorAll('dd')).some(
                  (value) => value.textContent.trim() === label,
                ),
            ),
          ) &&
          (showResult
            ? Array.from(summary?.querySelectorAll('dd') ?? [])
                .map((value) => value.textContent.trim())
                .join(',') === '1,1'
            : !summary) &&
          (!expectedText ||
            document.body.innerText.replace(/\s+/g, ' ').includes(expectedText))
        )
      },
      expectedSources,
      hasResult,
      headings[scenario],
    ),
  )
  const path = await evaluate(() => location.pathname)
  const match = /^\/investigations\/([^/]+)\/status$/.exec(path)
  assert.ok(match, 'Expected the investigation status route, got ' + path)
  return match[1]
}

async function runBrowser() {
  const vite = await preview({
    envDir: false,
    build: { outDir },
    preview: { host: '127.0.0.1', port: 0, proxy: { '/api': api } },
  })
  const profile = await mkdtemp(join(dirname(outDir), 'browser-'))
  try {
    const { port } = vite.httpServer.address()
    const browser = spawn(
      browserPath,
      [
        '--headless',
        '--disable-background-networking',
        '--disable-component-update',
        '--disable-extensions',
        '--no-first-run',
        '--no-proxy-server',
        '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
        '--remote-debugging-port=0',
        '--user-data-dir=' + profile,
        'about:blank',
      ],
      { stdio: 'ignore' },
    )
    const closed = new Promise((resolve) => browser.once('exit', resolve))
    try {
      await new Promise((resolve, reject) => {
        browser.once('spawn', resolve)
        browser.once('error', reject)
      })
      const id = await inspectBrowser(
        browser,
        'http://127.0.0.1:' + port,
        join(profile, 'DevToolsActivePort'),
      )
      console.log('GRAPHX_INVESTIGATION_ID=' + id)
    } finally {
      if (browser.pid) {
        try {
          await withTimeout(closed, 'Chromium shutdown')
        } catch {
          browser.kill('SIGKILL')
          await withTimeout(closed, 'Chromium termination', 15_000)
        }
      }
    }
  } finally {
    try {
      await vite.close()
    } finally {
      await rm(profile, {
        recursive: true,
        force: true,
        maxRetries: 10,
        retryDelay: 200,
      })
    }
  }
}

if (browserPath) await runBrowser()
else await build({ envDir: false, build: { outDir, emptyOutDir: false } })
