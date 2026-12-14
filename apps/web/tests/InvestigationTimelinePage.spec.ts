import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import App from '@/App.vue'
import { router } from '@/app/router'
import type { InvestigationTimeline, TimelineItem } from '@/shared/api'

const request = vi.hoisted(() => {
  const mock = vi.fn<typeof fetch>()
  vi.stubGlobal('fetch', mock)
  return mock
})

const uuid = (number: number) =>
  `10000000-0000-4000-8000-${String(number).padStart(12, '0')}`
const id = uuid(46)
const otherId = uuid(58)
const rootId = uuid(47)
const relatedId = uuid(48)
const artifactId = uuid(49)
const recordId = uuid(50)
const base = `/investigations/${id}`
const root = {
  id: rootId,
  type: 'person',
  status: 'active',
  display_name: 'Ирина Волкова',
} as const
const related = {
  id: relatedId,
  type: 'organization',
  status: 'active',
  display_name: 'Организация Восток',
} as const
const noTime = {
  valid_from: null,
  valid_to: null,
  valid_from_precision: 'unknown',
  valid_to_precision: 'unknown',
  temporal_basis: 'unknown',
  snapshot_at: null,
} as const
const published = '2024-07-12T10:00:00Z'
const retrieved = '2024-08-03T11:00:00Z'

function entry(
  number: number,
  overrides: Partial<TimelineItem> = {},
): TimelineItem {
  const claimId = uuid(number)
  return {
    key: claimId,
    kind: 'event',
    title: 'Назначение на должность',
    subject: root,
    related_entity: related,
    event_date: null,
    event_date_precision: 'unknown',
    temporal: noTime,
    evidence: [
      {
        claim_id: claimId,
        source_code: `Источник ${number}`,
        excerpt: null,
        evidence_url: `/api/v1/claims/${claimId}/evidence`,
      },
    ],
    ...overrides,
  }
}

function page(
  items: TimelineItem[] = [],
  nextCursor: string | null = null,
  version = 1,
  investigationId = id,
) {
  return Response.json({
    investigation_id: investigationId,
    state_version: version,
    items,
    next_cursor: nextCursor,
  } satisfies InvestigationTimeline)
}

const timelineResponse = vi.fn<(url: URL) => Response | Promise<Response>>()

function mountApp() {
  return mount(App, { global: { plugins: [router] } })
}

describe('Временная шкала расследования', () => {
  let wrapper: ReturnType<typeof mountApp>
  let currentRoot: string
  let activeMembers: string[]

  beforeEach(() => {
    currentRoot = rootId
    activeMembers = [rootId, relatedId]
    request.mockReset()
    timelineResponse.mockReset()
    timelineResponse.mockImplementation(() => page())
    request.mockImplementation(async (input) => {
      const url = new URL(String(input), 'http://localhost')
      if (/^\/api\/v1\/investigations\/[^/]+\/timeline$/.test(url.pathname))
        return timelineResponse(url)
      const statusId = url.pathname.match(
        /^\/api\/v1\/investigations\/([^/]+)\/status$/,
      )?.[1]
      if (statusId) {
        const member = url.searchParams.get('member_entity_id')
        return Response.json({
          id: statusId,
          status: 'completed',
          stage: 'completed',
          pending_review_count: 0,
          root_entity_id: statusId === otherId ? relatedId : currentRoot,
          ...(member !== null && {
            member_entity_active: activeMembers.includes(member),
          }),
          sources: [],
          progress: { known_jobs: 0, active_jobs: 0, terminal_jobs: 0 },
          partial_result: { succeeded_jobs: 0, sources_with_results: 0 },
        })
      }
      if (url.pathname === `/api/v1/entities/${relatedId}`) {
        return Response.json({
          ...related,
          names: [],
          identifiers: [],
          attributes: [],
        })
      }
      const claimId = url.pathname.match(
        /^\/api\/v1\/claims\/([^/]+)\/evidence$/,
      )?.[1]
      if (claimId) {
        return Response.json({
          claim: {
            id: claimId,
            subject_source_record_id: recordId,
            raw_value: `Запись ${claimId}`,
          },
          source_record: {
            id: recordId,
            source_code: 'Реестр',
            record_type: 'row',
          },
          artifact: {
            id: artifactId,
            media_type: 'text/csv',
            byte_size: 4,
            published_at: published,
            retrieved_at: retrieved,
            content_url: `/api/v1/artifacts/${artifactId}/content`,
          },
          evidence_locator: { row: 3 },
        })
      }
      if (url.pathname === `/api/v1/artifacts/${artifactId}/content`)
        return new Response('data')
      throw new Error(`Unexpected request ${url.pathname}`)
    })
  })

  afterEach(() => {
    wrapper?.unmount()
    vi.restoreAllMocks()
  })

  async function open(path: string) {
    await router.replace(`${base}/${path}`)
    wrapper = mountApp()
    await flushPromises()
  }

  async function action(label: string) {
    const control = wrapper
      .findAll('a, button')
      .find((item) => item.text() === label)
    expect(control, label).toBeDefined()
    await control!.trigger('click')
    await flushPromises()
  }

  it('открывает шкалу из обзора и возвращается в исходную карточку', async () => {
    await open('status')
    await action('Временная шкала')
    expect(router.currentRoute.value.path).toBe(`${base}/timeline`)
    expect(wrapper.get('nav a[aria-current="page"]').text()).toBe(
      'Временная шкала',
    )
    expect(wrapper.get(`nav a[href="${base}/entities/${rootId}"]`).text()).toBe(
      'Карточка',
    )
    await action('Обзор')
    expect(router.currentRoute.value.path).toBe(`${base}/status`)
    await router.push(`${base}/entities/${relatedId}`)
    await flushPromises()
    await action('Временная шкала')
    await action('Карточка')
    expect(router.currentRoute.value.path).toBe(`${base}/entities/${relatedId}`)
    expect(router.currentRoute.value.query.timeline_card).toBeUndefined()
  })

  it('при смене расследования сбрасывает старую шкалу и ссылку на карточку', async () => {
    const otherBase = `/investigations/${otherId}`
    let respond!: (response: Response) => void
    timelineResponse
      .mockReturnValueOnce(page([entry(51)]))
      .mockReturnValueOnce(
        new Promise((resolve) => {
          respond = resolve
        }),
      )
      .mockReturnValueOnce(page([entry(52)], null, 1, otherId))
    await router.replace({
      path: `${base}/timeline`,
      state: { resolvedEntityId: rootId },
    })
    wrapper = mountApp()
    await flushPromises()
    expect(wrapper.get(`nav a[href="${base}/entities/${rootId}"]`).text()).toBe(
      'Карточка',
    )
    await action('Обновить шкалу')
    const previousSignal = request.mock.lastCall?.[1]?.signal
    await router.replace(`${otherBase}/timeline`)
    await flushPromises()
    expect(previousSignal?.aborted).toBe(true)
    respond(page([entry(53)]))
    await flushPromises()
    expect(wrapper.text()).toContain('Источник 52')
    expect(wrapper.text()).not.toMatch(/Источник 51|Источник 53/)
    expect(
      wrapper.get(`nav a[href="${otherBase}/entities/${relatedId}"]`).text(),
    ).toBe('Карточка')
  })

  it('после обновления шкалы ведёт к действующей карточке', async () => {
    await open(`timeline?timeline_card=${rootId}`)
    expect(wrapper.get(`nav a[href="${base}/entities/${rootId}"]`).text()).toBe(
      'Карточка',
    )
    currentRoot = relatedId
    activeMembers = [relatedId]
    timelineResponse.mockReturnValueOnce(page([], null, 2))
    await action('Обновить шкалу')
    expect(
      wrapper.get(`nav a[href="${base}/entities/${relatedId}"]`).text(),
    ).toBe('Карточка')
    expect(
      wrapper.find(`nav a[href="${base}/entities/${rootId}"]`).exists(),
    ).toBe(false)
  })

  it('показывает каждую версию с её точностью, границами и доказательством', async () => {
    const items = [
      entry(51, { event_date: '2024-07-10', event_date_precision: 'day' }),
      entry(52, { event_date: '2024-06-01', event_date_precision: 'month' }),
      entry(53, {
        kind: 'snapshot',
        temporal: {
          ...noTime,
          temporal_basis: 'snapshot',
          snapshot_at: '2024-05-01T22:00:00-03:00',
        },
      }),
      entry(54, {
        kind: 'interval',
        temporal: {
          ...noTime,
          temporal_basis: 'explicit',
          valid_from: '2024-03-10',
          valid_from_precision: 'approximate',
        },
      }),
      entry(55, { event_date: '2024-01-01', event_date_precision: 'year' }),
      entry(56, {
        kind: 'interval',
        temporal: {
          ...noTime,
          temporal_basis: 'explicit',
          valid_from: '2023-02-01',
          valid_to: '2023-05-25',
          valid_from_precision: 'day',
          valid_to_precision: 'day',
        },
      }),
      entry(57),
    ]
    timelineResponse.mockImplementation(() => page(items))
    await open('timeline')
    expect(wrapper.get(`nav a[href="${base}/entities/${rootId}"]`).text()).toBe(
      'Карточка',
    )

    const rows = wrapper.findAll('.timeline-entry')
    expect(rows.map((row) => row.get('.timeline-kind').text())).toEqual([
      'Событие',
      'Событие',
      'Снимок',
      'Период действия',
      'Событие',
      'Период действия',
      'Событие',
    ])
    expect(rows[0]!.text()).toContain('10 июля 2024')
    expect(rows[1]!.text()).toContain('июнь 2024')
    expect(rows[1]!.text()).not.toContain('1 июня')
    expect(rows[2]!.text()).toContain('Подтверждено на дату')
    expect(rows[2]!.text()).toContain('2 мая 2024')
    expect(rows[2]!.text()).not.toMatch(/Начало действия|Конец действия/)
    expect(rows[3]!.text()).toContain('примерно 10 марта 2024')
    expect(rows[3]!.text()).toContain(
      'Конец действия (не включительно)Неизвестно',
    )
    expect(rows[3]!.find('.exact-bounds').exists()).toBe(false)
    expect(rows[4]!.text()).toContain('2024 год')
    expect(rows[4]!.text()).not.toContain('1 января')
    expect(rows[5]!.find('.exact-bounds').exists()).toBe(true)
    expect(rows[6]!.text()).toContain('Дата событияНеизвестно')

    for (const [index, row] of rows.entries()) {
      await row.get('button[aria-expanded]').trigger('click')
      await flushPromises()
      expect(row.text()).toContain(`Запись ${items[index]!.key}`)
      expect(row.text()).toContain('Реестр')
      expect(row.text()).toContain(`Дата публикации материала${published}`)
      expect(row.text()).toContain(
        `Дата получения материала GraphX${retrieved}`,
      )
    }

    const objectUrl = vi
      .spyOn(URL, 'createObjectURL')
      .mockReturnValue('blob:original')
    const download = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => {})
    await rows[2]!.get('.evidence-details button').trigger('click')
    await flushPromises()
    expect(
      request.mock.calls.some(([input]) =>
        String(input).endsWith(`/artifacts/${artifactId}/content`),
      ),
    ).toBe(true)
    expect(objectUrl).toHaveBeenCalledOnce()
    expect(download).toHaveBeenCalledOnce()
  })

  it('различает загрузку, первичную ошибку, пустую шкалу и ошибку обновления', async () => {
    let respond!: (response: Response) => void
    timelineResponse.mockReturnValueOnce(
      new Promise((resolve) => {
        respond = resolve
      }),
    )
    await open('timeline')
    expect(wrapper.text()).toContain('Загружаем временную шкалу…')
    expect(wrapper.text()).not.toContain('Временная шкала пока пуста')
    respond(new Response(null, { status: 503 }))
    await flushPromises()
    expect(wrapper.get('[role=alert]').text()).toContain(
      'Временная шкала недоступна',
    )
    expect(wrapper.text()).not.toContain('Временная шкала пока пуста')
    await action('Повторить')
    expect(wrapper.text()).toContain('Временная шкала пока пуста')

    timelineResponse.mockReturnValueOnce(page([entry(57)]))
    await action('Обновить шкалу')
    timelineResponse.mockReturnValueOnce(new Response(null, { status: 503 }))
    await action('Обновить шкалу')
    expect(wrapper.get('[role=alert]').text()).toContain(
      'Не удалось обновить временную шкалу',
    )
    expect(wrapper.findAll('.timeline-entry')).toHaveLength(1)
    await action('Доказательство')
    expect(wrapper.text()).toContain(`Запись ${uuid(57)}`)
  })

  it('показывает снимки на границах диапазона RFC3339 с учётом UTC и эры', async () => {
    const timestamps = [
      '9999-12-31T00:01:00-23:59',
      '0000-01-01T22:59:00+23:59',
    ]
    const snapshots = timestamps.map((snapshotAt, index) =>
      entry(60 + index, {
        kind: 'snapshot',
        temporal: {
          ...noTime,
          temporal_basis: 'snapshot',
          snapshot_at: snapshotAt,
        },
      }),
    )
    timelineResponse.mockReturnValueOnce(page(snapshots))
    await open('timeline')
    const times = wrapper.findAll('.timeline-snapshot time')
    expect(times.map((time) => time.attributes('datetime'))).toEqual(timestamps)
    expect(times[0]!.text()).toContain('1 января 10000')
    expect(times[1]!.text()).toContain('31 декабря 2 г. до н. э.')
  })

  it('повторяет загрузку по курсору и сохраняет старую страницу при смене версии', async () => {
    const cursor = '8317:claim+signature'
    timelineResponse
      .mockReturnValueOnce(page([entry(51)], cursor))
      .mockReturnValueOnce(new Response(null, { status: 503 }))
      .mockReturnValueOnce(page([entry(52)], 'next'))
      .mockReturnValueOnce(page([entry(53)], null, 2))
      .mockReturnValueOnce(page([entry(53)], null, 2))
    await open('timeline')
    await action('Загрузить ещё')
    expect(wrapper.get('[role=alert]').text()).toContain(
      'Не удалось загрузить следующие записи',
    )
    expect(wrapper.findAll('.timeline-entry')).toHaveLength(1)
    await action('Повторить')
    expect(
      timelineResponse.mock.calls
        .slice(1, 3)
        .map(([url]) => url.searchParams.get('cursor')),
    ).toEqual([cursor, cursor])
    expect(wrapper.findAll('.timeline-entry')).toHaveLength(2)
    await action('Загрузить ещё')
    expect(wrapper.get('[role=alert]').text()).toContain(
      'Временная шкала изменилась',
    )
    expect(wrapper.findAll('.timeline-entry')).toHaveLength(2)
    expect(wrapper.text()).not.toContain('Источник 53')
    await action('Обновить шкалу')
    expect(timelineResponse.mock.lastCall?.[0].searchParams.has('cursor')).toBe(
      false,
    )
    expect(wrapper.findAll('.timeline-entry')).toHaveLength(1)
    expect(wrapper.text()).toContain('Источник 53')
  })
})
