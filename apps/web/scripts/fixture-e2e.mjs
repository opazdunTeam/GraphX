/* global document, location */

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdir, mkdtemp, readFile, readdir, rm } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { build, preview } from 'vite'

const [outDir, browserPath, api, scenario, investigationId] =
  process.argv.slice(2)
const decisionScenarios = ['select-candidate', 'none-of-above']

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
    async send(method, params, timeout) {
      await withTimeout(opened, 'Chromium debugging socket')
      assert.equal(socket.readyState, WebSocket.OPEN)
      const id = ++sequence
      const response = new Promise((resolve, reject) => {
        pending.set(id, { resolve, reject })
        socket.send(JSON.stringify({ id, method, params }))
      })
      try {
        return await withTimeout(response, method, timeout)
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
    const downloads = join(dirname(portFile), 'downloads')
    if (decisionScenarios.includes(scenario)) {
      await mkdir(downloads)
      await browserPage.send('Browser.setDownloadBehavior', {
        behavior: 'allow',
        downloadPath: downloads,
      })
    }
    if (scenario === 'icij-confirmation') {
      await browserPage.send('Emulation.setDeviceMetricsOverride', {
        width: 390,
        height: 844,
        deviceScaleFactor: 1,
        mobile: false,
      })
    }
    const path = investigationId
      ? '/investigations/' + investigationId + '/status'
      : '/'
    const navigation = await browserPage.send(
      'Page.navigate',
      { url: origin + path },
      15_000,
    )
    assert.equal(navigation.errorText, undefined)
    const evaluate = async (action, ...args) => {
      const { result, exceptionDetails } = await browserPage.send(
        'Runtime.evaluate',
        {
          expression: '(' + action + ')(...' + JSON.stringify(args) + ')',
          returnByValue: true,
        },
      )
      assert.equal(exceptionDetails, undefined, result.description)
      return result.value
    }
    if (
      decisionScenarios.includes(scenario) ||
      scenario === 'corrupt-original'
    ) {
      return await verifyEntityFlow(evaluate, downloads)
    }
    if (scenario === 'icij-decision') return await verifyIcijDecision(evaluate)
    if (scenario === 'kase') {
      await waitFor('person sources', () =>
        evaluate(() => !!document.querySelector('input[value="fixture"]')),
      )
      assert.equal(
        await evaluate(() => !!document.querySelector('[data-source="kase"]')),
        false,
      )
      await evaluate(() => {
        const type = document.querySelector('.subject-fields select')
        type.value = 'organization'
        type.dispatchEvent(new Event('change', { bubbles: true }))
      })
      await submitInvestigation(evaluate, 'kase', 'KZAP')
      return await waitFor('investigation status route', () =>
        evaluate(
          () =>
            /^\/investigations\/([^/]+)\/status$/.exec(location.pathname)?.[1],
        ),
      )
    }
    return await verifyPage(evaluate)
  } finally {
    await browserPage.send('Browser.close').catch(() => {})
    browserPage.close()
  }
}

async function submitInvestigation(evaluate, source, subject) {
  await waitFor(source + ' in the source catalog', () =>
    evaluate(
      (code) =>
        !!document.querySelector(
          code === 'fixture'
            ? 'input[value="fixture"]'
            : `[data-source="${code}"]`,
        ),
      source,
    ),
  )
  await evaluate(
    (code, displayName) => {
      const name = document.querySelector('input[name="subject-name"]')
      name.value = displayName
      name.dispatchEvent(new Event('input', { bubbles: true }))
      const mode = code === 'fixture' ? 'fixture' : 'real'
      document
        .querySelector(`input[name="source-mode"][value="${mode}"]`)
        .click()
      document.querySelector('button[type="submit"]').click()
    },
    source,
    subject,
  )
  await waitFor('investigation accepted', () =>
    evaluate(() => document.body.innerText.includes('Расследование запущено')),
  )
}

async function verifyEntityFlow(evaluate, downloads) {
  const saving = decisionScenarios.includes(scenario)
  if (saving) await submitInvestigation(evaluate, 'fixture', 'Ada Fixture')
  const statusPath = await evaluate(() => location.pathname)
  const match = /^\/investigations\/([^/]+)\/status$/.exec(statusPath)
  assert.ok(match, 'Expected the investigation status route, got ' + statusPath)

  const click = (selector, label) =>
    waitFor(label ?? selector, () =>
      evaluate(
        (query, text) => {
          const element = Array.from(document.querySelectorAll(query)).find(
            (item) =>
              (!text || item.textContent.trim() === text) && !item.disabled,
          )
          if (!element) return false
          element.click()
          return true
        },
        selector,
        label,
      ),
    )
  const review = async () => {
    await click('a[href$="/reviews"]')
    await click('a[href^="/reviews/"]', 'Ada Fixture')
  }
  const expectText = (selector, text) =>
    waitFor(text, () =>
      evaluate(
        (query, expected) =>
          document
            .querySelector(query)
            ?.innerText.replace(/\s+/g, ' ')
            .includes(expected),
        selector,
        text,
      ),
    )
  const verifyEvidence = async () => {
    await click('.evidence-view > button, .evidence-group > button')
    await expectText('.evidence-details', '/person/name')
    await expectText('.evidence-details', 'fixture-person-1')
    await expectText('.evidence-details', 'Ada Fixture')
  }

  if (saving) await expectText('.next-action', 'Открытых проверок: 1')
  await review()
  await expectText(
    '#page-title',
    saving ? 'Это тот же человек?' : 'Проверка совпадения',
  )
  const reviewPath = await evaluate(() => location.pathname)
  if (saving) {
    await verifyEvidence()
    const scores = await evaluate(() =>
      Array.from(document.querySelectorAll('.candidate details p'), (item) =>
        Number(item.textContent.match(/: ([\d.]+)\./)?.[1]),
      ),
    )
    assert.equal(scores.length, 2)
    assert.ok(scores[0] > scores[1])
    await click(
      scenario === 'select-candidate'
        ? '.candidate input[name="candidate"]'
        : 'input[value="none_of_above"]',
    )
    await click('button[type="submit"]')
    await expectText('#decision-saved', 'Решение сохранено')
    await click('nav a', 'Обзор')
    await expectText('#page-title', 'Статус расследования')
    await expectText('.progress-panel', '2 из 2')
  }
  await click('a', 'Открыть карточку')
  const entityPath = await evaluate(() => location.pathname)
  const persistedReview = await fetch(api + '/api/v1' + reviewPath, {
    signal: AbortSignal.timeout(15_000),
  })
  assert.equal(persistedReview.status, 200)
  const { decision } = await persistedReview.json()
  assert.equal(
    entityPath,
    `/investigations/${match[1]}/entities/${decision.entity_id}`,
  )
  await expectText('#page-title', 'Ada Fixture')
  await verifyEvidence()
  await click('.evidence-details button', 'Скачать оригинал')
  if (saving) {
    const original = await waitFor('original download', async () => {
      const files = await readdir(downloads)
      const file = files.find((value) => /^[\da-f-]{36}\.json$/i.test(value))
      return file ? readFile(join(downloads, file), 'utf8') : null
    })
    assert.equal(
      original,
      '{"case":"success","person":{"external_id":"fixture-person-1","name":"Ada Fixture"}}',
    )
  } else {
    await expectText('.evidence-details [role="alert"]', 'Оригинал повреждён')
    await expectText('#page-title', 'Ada Fixture')
    await expectText(
      '.entity-section:last-child',
      'Нет данных о других атрибутах.',
    )
  }
  await click('nav a', 'Обзор')
  await expectText('#page-title', 'Статус расследования')
  assert.equal(await evaluate(() => location.pathname), statusPath)
  await review()
  await click('a', 'Открыть карточку')
  await expectText('#page-title', 'Ada Fixture')
  assert.equal(await evaluate(() => location.pathname), entityPath)
  return match[1]
}

async function verifyIcijDecision(evaluate) {
  const statusPath = await evaluate(() => location.pathname)
  await waitFor('pending ICIJ review', () =>
    evaluate(() => {
      const link = document.querySelector(
        '.next-action a[href^="/investigations/"]',
      )
      if (!link?.innerText.includes('Проверить совпадения')) return false
      link.click()
      return true
    }),
  )
  await waitFor('ICIJ review link', () =>
    evaluate(() => {
      const link = document.querySelector('a[href^="/reviews/"]')
      if (!link) return false
      link.click()
      return true
    }),
  )
  await waitFor('ICIJ candidate explainability', () =>
    evaluate(
      () =>
        document.body.innerText.includes('Совпадение нормализованного имени') &&
        document.body.innerText.includes('Тип записи подтверждён: человек'),
    ),
  )
  const reviewPath = await evaluate(() => location.pathname)
  const pendingReview = await fetch(api + '/api/v1' + reviewPath, {
    signal: AbortSignal.timeout(15_000),
  })
  assert.equal(pendingReview.status, 200)
  const { candidates } = await pendingReview.json()
  const selectedCandidateId = await evaluate(() => {
    const candidate = document.querySelector(
      '.candidate input[name="candidate"]:enabled',
    )
    if (!candidate) return null
    candidate.click()
    return candidate.value
  })
  assert.ok(selectedCandidateId)
  const selectedEntityId = candidates.find(
    (candidate) => candidate.id === selectedCandidateId,
  )?.entity.id
  assert.ok(selectedEntityId)
  await waitFor('save ICIJ review decision', () =>
    evaluate(() => {
      const button = document.querySelector('button[type="submit"]:enabled')
      if (!button) return false
      button.click()
      return true
    }),
  )
  await waitFor('confirmation after decision', () =>
    evaluate(
      () =>
        document.querySelector('#decision-saved')?.innerText ===
        'Решение сохранено',
    ),
  )
  await waitFor('resolved entity link', () =>
    evaluate(() => {
      const link = [...document.querySelectorAll('a')].find(
        (item) => item.innerText.trim() === 'Открыть карточку',
      )
      if (!link) return false
      link.click()
      return true
    }),
  )
  await waitFor('resolved entity card', () =>
    evaluate(
      () =>
        location.pathname.includes('/entities/') &&
        document.querySelector('#page-title')?.innerText === 'Ada Fixture',
    ),
  )
  const persistedReview = await fetch(api + '/api/v1' + reviewPath, {
    signal: AbortSignal.timeout(15_000),
  })
  assert.equal(persistedReview.status, 200)
  const { decision } = await persistedReview.json()
  assert.equal(decision.candidate_id, selectedCandidateId)
  assert.equal(decision.entity_id, selectedEntityId)
  assert.equal(
    await evaluate(() => location.pathname),
    `/investigations/${statusPath.split('/')[2]}/entities/${selectedEntityId}`,
  )
  return statusPath.split('/')[2]
}

async function confirmOfficerType(evaluate, externalId, type, note, reason) {
  const clickInRecord = async (label) =>
    waitFor(label + ' for ' + externalId, () =>
      evaluate(
        (id, text) => {
          const row = [...document.querySelectorAll('.record-row')].find(
            (item) => item.innerText.includes(id),
          )
          const button = [...(row?.querySelectorAll('button') ?? [])].find(
            (item) => item.innerText.trim() === text && !item.disabled,
          )
          if (!button) return false
          if (text === 'Подтвердить тип') {
            row.querySelector('h4')?.focus()
            button.form.requestSubmit(button)
          } else {
            button.focus()
            button.click()
          }
          return true
        },
        externalId,
        label,
      ),
    )
  await clickInRecord('Посмотреть запись источника')
  await waitFor('original ICIJ row and attribution', () =>
    evaluate(
      (id, expectedNote) => {
        const row = [...document.querySelectorAll('.record-row')].find((item) =>
          item.innerText.includes(id),
        )
        const evidence = row?.querySelector('.evidence-details')
        return (
          evidence?.innerText.includes('Исходные поля') &&
          evidence
            .querySelector('details')
            ?.textContent.includes(expectedNote) &&
          evidence.innerText.includes('nodes-officers.csv') &&
          evidence.innerText.includes(
            'International Consortium of Investigative Journalists',
          ) &&
          evidence.querySelector('a[href="https://offshoreleaks.icij.org/"]')
        )
      },
      externalId,
      note,
    ),
  )
  await clickInRecord('Уточнить тип записи')
  assert.ok(
    await evaluate(
      () =>
        document.documentElement.scrollWidth <= document.defaultView.innerWidth,
    ),
  )
  await evaluate(
    (id, entityType) => {
      const row = [...document.querySelectorAll('.record-row')].find((item) =>
        item.innerText.includes(id),
      )
      const typeInput = row.querySelector(
        `.officer-type-form input[value="${entityType}"]`,
      )
      typeInput.click()
      if (entityType === 'organization') {
        row.querySelector('.officer-type-form input[value="url"]').click()
      } else {
        row.querySelector('.officer-type-form input[value="record"]').click()
      }
    },
    externalId,
    type,
  )
  await evaluate(
    (id, entityType, explanation) => {
      const row = [...document.querySelectorAll('.record-row')].find((item) =>
        item.innerText.includes(id),
      )
      if (entityType === 'organization') {
        const url = row.querySelector('.officer-type-form input[type="url"]')
        url.value = 'https://example.test/registry'
        url.dispatchEvent(new Event('input', { bubbles: true }))
      }
      if (explanation) {
        const reasonInput = row.querySelector('textarea')
        reasonInput.value = explanation
        reasonInput.dispatchEvent(new Event('input', { bubbles: true }))
      }
    },
    externalId,
    type,
    reason,
  )
  await clickInRecord('Подтвердить тип')
  if (type === 'person') {
    await waitFor('keyboard focus moves to matching review', () =>
      evaluate(
        () =>
          document.activeElement?.textContent.trim() === 'Проверить совпадение',
      ),
    )
  }
}

async function verifyPage(evaluate) {
  if (scenario === 'success' || scenario === 'icij') {
    const source = scenario === 'icij' ? 'icij' : 'fixture'
    await submitInvestigation(evaluate, source, 'Ada Fixture')
  }

  const expectedSources = {
    icij: { icij: 'Сбор завершён' },
    'icij-confirmation': { icij: 'Сбор завершён' },
    success: { fixture: 'Сбор завершён' },
    not_found: { fixture: 'Ничего не найдено' },
    partial: { fixture: 'Сбор завершён', 'fixture-e2e-failure': 'Ошибка' },
    cancelled: { fixture: 'Отменён' },
  }[scenario]
  const isIcij = ['icij', 'icij-confirmation'].includes(scenario)
  const hasResult = isIcij || ['success', 'partial'].includes(scenario)
  const headings = { partial: '2 из 2', cancelled: 'Отменено' }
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
                row.dataset.sourceCode === source &&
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
  if (scenario === 'success' || isIcij) {
    const expected = isIcij ? 2 : 1
    await evaluate(() =>
      document.querySelector('.source-results-heading button').click(),
    )
    await waitFor('source records displayed', () =>
      evaluate(
        (size) => document.querySelectorAll('.record-row').length === size,
        expected,
      ),
    )
    const recordState = await evaluate(() => ({
      text: document.querySelector('.record-list').innerText,
      reviews: document.querySelectorAll('.record-list a[href^="/reviews/"]')
        .length,
    }))
    if (isIcij) {
      assert.match(recordState.text, /Уточните тип записи/)
      assert.equal(recordState.reviews, 0)
      assert.equal(
        await evaluate(
          () =>
            document.querySelectorAll('.record-row .officer-type-form').length,
        ),
        0,
      )
      if (scenario === 'icij-confirmation') {
        await confirmOfficerType(
          evaluate,
          '99000006',
          'organization',
          'Synthetic register documents a company',
        )
        await waitFor('incompatible Officer type', () =>
          evaluate(() =>
            document
              .querySelector('.record-list')
              ?.innerText.includes(
                'Подтверждена организация. Запись исключена из поиска по человеку.',
              ),
          ),
        )
        await confirmOfficerType(
          evaluate,
          '99000005',
          'person',
          'Synthetic biography documents a person',
          'Синтетическая биография подтверждает персону.',
        )
        await waitFor('review available after confirmation', () =>
          evaluate(
            () =>
              document.querySelectorAll('.record-list a[href^="/reviews/"]')
                .length === 1,
          ),
        )
      }
    } else {
      assert.match(recordState.text, /Ada Fixture/)
      assert.equal(recordState.reviews, 1)
    }
    if (scenario === 'success') {
      await evaluate(() =>
        document.querySelector('.record-evidence button').click(),
      )
      await waitFor('source record evidence and original action', () =>
        evaluate(() =>
          document
            .querySelector('.record-evidence .evidence-details')
            ?.innerText.includes('Скачать оригинал'),
        ),
      )
    }
  }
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
