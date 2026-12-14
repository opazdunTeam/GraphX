import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import App from '@/App.vue'
import { router } from '@/app/router'
import type { InvestigationGraph, RelationshipDetails } from '@/shared/api'

const request = vi.hoisted(() => {
  const mock = vi.fn<typeof fetch>()
  vi.stubGlobal('fetch', mock)
  return mock
})

const id = '10000000-0000-4000-8000-000000000045'
const person = '10000000-0000-4000-8000-000000000046'
const organization = '10000000-0000-4000-8000-000000000047'
const relationship = '10000000-0000-4000-8000-000000000048'
const claim = '10000000-0000-4000-8000-000000000049'
const secondClaim = '10000000-0000-4000-8000-000000000050'
const record = '10000000-0000-4000-8000-000000000051'
const addedClaim = '10000000-0000-4000-8000-000000000042'
const otherPerson = '10000000-0000-4000-8000-000000000053'
const otherRelationship = '10000000-0000-4000-8000-000000000054'
const timestamp = '2026-11-28T08:30:00Z'
const base = `/investigations/${id}`
const temporal = {
  valid_from: null,
  valid_to: null,
  valid_from_precision: 'unknown',
  valid_to_precision: 'unknown',
  snapshot_at: null,
  temporal_basis: 'unknown',
} as const
const evidence = {
  claim_id: claim,
  evidence_url: `/api/v1/claims/${claim}/evidence`,
  source_code: 'fixture',
  excerpt: null,
}
const personSummary = {
  id: person,
  type: 'person',
  display_name: 'Ирина Волкова',
  status: 'active',
} as const
const organizationSummary = {
  id: organization,
  type: 'organization',
  display_name: 'Организация Восток',
  status: 'active',
} as const
const factual = {
  relationship_id: relationship,
  source_entity_id: person,
  target_entity_id: organization,
  type: 'organization_role',
  source_role: 'Директор',
  target_role: null,
  share: 12.5,
  share_exact: '12.5000',
  temporal,
  evidence: [evidence],
}
function snapshot(
  overrides: Partial<InvestigationGraph> = {},
): InvestigationGraph {
  return {
    investigation_id: id,
    state_version: 1,
    generated_at: timestamp,
    incomplete: false,
    unavailable_sources: [],
    nodes: [
      { entity: personSummary, root: true, depth: 0, evidence: [evidence] },
      { entity: organizationSummary, root: false, depth: 1, evidence: [] },
    ],
    factual_edges: [factual],
    derived_edges: [],
    hypotheses: [],
    ...overrides,
  }
}

function syntheticAnalysis() {
  const otherEvidence = {
    ...evidence,
    claim_id: addedClaim,
    evidence_url: `/api/v1/claims/${addedClaim}/evidence`,
    source_code: 'fixture-second-role',
  }
  const grounds = {
    source_entity_id: person,
    target_entity_id: otherPerson,
    rule_version: '1',
    supporting_claim_ids: [claim, addedClaim],
    evidence: [evidence, otherEvidence],
  }
  const graph = snapshot({
    factual_edges: [
      {
        ...factual,
        temporal: {
          ...temporal,
          snapshot_at: '2021-12-31T00:00:00Z',
          temporal_basis: 'snapshot',
        },
      },
    ],
    derived_edges: [
      {
        ...grounds,
        key: 'shared-organization-fixture',
        type: 'shared_organization',
        rule_code: 'shared_organization',
        explanation:
          'У обеих персон есть подтверждённая роль в одной организации.',
        supporting_relationship_ids: [relationship, otherRelationship],
      },
    ],
    hypotheses: [
      {
        ...grounds,
        key: 'undated-roles-fixture',
        type: 'possible_role_overlap',
        rule_code: 'undated_roles',
        explanation: 'Роли в общей организации могли пересекаться во времени.',
        limitations: ['Для одной роли отсутствуют датированные основания.'],
      },
    ],
  })
  graph.nodes.push({
    entity: {
      ...personSummary,
      id: otherPerson,
      display_name: 'Павел Соколов',
    },
    root: false,
    depth: 2,
    evidence: [otherEvidence],
  })
  graph.factual_edges.push({
    ...factual,
    source_entity_id: otherPerson,
    relationship_id: otherRelationship,
    evidence: [otherEvidence],
  })
  return graph
}

function responseFor(input: Parameters<typeof fetch>[0], graph = snapshot()) {
  const { pathname, searchParams } = new URL(String(input), 'http://localhost')
  if (pathname === `/api/v1${base}/graph`) {
    return Response.json({
      ...graph,
      derived_edges: searchParams.has('include_derived')
        ? graph.derived_edges
        : [],
      hypotheses: searchParams.has('include_hypotheses')
        ? graph.hypotheses
        : [],
    })
  }
  if (pathname === `/api/v1${base}/status`) {
    return Response.json({
      id,
      status: 'completed',
      stage: 'completed',
      pending_review_count: 0,
      root_entity_id: person,
      sources: [],
      progress: { known_jobs: 0, active_jobs: 0, terminal_jobs: 0 },
      partial_result: { succeeded_jobs: 0, sources_with_results: 0 },
    })
  }
  if (pathname === `/api/v1/entities/${person}`) {
    return Response.json({
      ...personSummary,
      names: [],
      identifiers: [],
      attributes: [],
    })
  }
  const fact = graph.factual_edges.find(
    (edge) => pathname === `/api/v1/relationships/${edge.relationship_id}`,
  )
  if (fact) {
    const source = graph.nodes.find(
      ({ entity }) => entity.id === fact.source_entity_id,
    )!.entity
    const target = graph.nodes.find(
      ({ entity }) => entity.id === fact.target_entity_id,
    )!.entity
    const cursor = searchParams.get('cursor')
    const pagination = fact.relationship_id === relationship
    return Response.json({
      ...fact,
      id: fact.relationship_id,
      source,
      target,
      attributes: {},
      projection_claim_id: fact.evidence[0]!.claim_id,
      next_cursor: pagination && !cursor ? claim : null,
      evidence: cursor
        ? [
            {
              ...evidence,
              source_code: 'second fixture',
              claim_id: secondClaim,
              evidence_url: `/api/v1/claims/${secondClaim}/evidence`,
            },
          ]
        : fact.evidence,
    } satisfies RelationshipDetails)
  }
  const requestedClaim = [claim, secondClaim, addedClaim].find(
    (item) => pathname === `/api/v1/claims/${item}/evidence`,
  )
  if (requestedClaim) {
    return Response.json({
      claim: {
        id: requestedClaim,
        subject_source_record_id: record,
        raw_value:
          requestedClaim === addedClaim
            ? 'Подтверждение роли Павла Соколова'
            : 'Фрагмент из оригинала',
      },
      source_record: { id: record, source_code: 'fixture', record_type: 'row' },
      artifact: { id: record },
      evidence_locator: { row: 3 },
    })
  }
  throw new Error(`Unexpected request ${pathname}`)
}

function mountApp() {
  return mount(App, { global: { plugins: [router] } })
}

describe('Компактный граф расследования', () => {
  let wrapper: ReturnType<typeof mountApp>

  beforeEach(() => {
    request.mockReset()
    request.mockImplementation(async (input) => responseFor(input))
  })

  afterEach(() => {
    wrapper?.unmount()
    vi.useRealTimers()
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
      .find((item) => item.text().includes(label))
    expect(control, label).toBeDefined()
    await control!.trigger('click')
    await flushPromises()
  }

  it('переходит из статуса в ограниченный граф, из узла в карточку и сохраняет выбор при возврате', async () => {
    await open('status')
    await action('Граф')
    expect(
      request.mock.calls.some(([input]) =>
        String(input).endsWith(`${base}/graph?limit=50&depth=2`),
      ),
    ).toBe(true)
    expect(
      wrapper.find('svg[aria-label="Схема связей расследования"]').exists(),
    ).toBe(true)
    await wrapper
      .get('g[aria-label="Открыть карточку: Ирина Волкова"]')
      .trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(`${base}/entities/${person}`)
    expect(wrapper.text()).toContain('Имена и варианты из источников')
    expect(wrapper.get('#graph-node-evidence').text()).toContain(
      'Доказательства узла графа',
    )
    await action('Доказательство')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
    await action('Граф')
    expect(wrapper.get('g.node.selected').attributes('aria-label')).toContain(
      'Ирина Волкова',
    )
    await action('Обзор')
    await action('Граф')
    expect(router.currentRoute.value.query.selected).toBe(`node:${person}`)
  })

  it('карточка после перечитывания берёт доказательства из актуального ответа', async () => {
    await router.replace({
      path: `${base}/entities/${person}`,
      state: {
        fromInvestigationGraph: true,
        graphNodeEvidence: {
          investigationId: id,
          entityId: person,
          claims: [evidence],
        },
      },
    })
    const graph = snapshot()
    graph.nodes[0]!.evidence = []
    graph.factual_edges = []
    request.mockImplementation(async (input) => responseFor(input, graph))
    wrapper = mountApp()
    await flushPromises()
    expect(wrapper.text()).toContain('Нет данных об именах в источниках')
    expect(wrapper.find('#graph-node-evidence').exists()).toBe(false)
    expect(request).toHaveBeenCalledWith(
      `/api/v1${base}/graph?limit=50&depth=2`,
      expect.any(Object),
    )
    expect(
      wrapper
        .findAll('button')
        .some((button) => button.text() === 'Доказательство'),
    ).toBe(false)
  })

  it('демо #47 на синтетических данных: разделяет три уровня и открывает доказательство из опорного факта', async () => {
    const graph = syntheticAnalysis()
    request.mockImplementation(async (input) => responseFor(input, graph))
    await open('graph')
    const graphQueries = () =>
      request.mock.calls
        .map(([input]) => new URL(String(input), 'http://localhost'))
        .filter(({ pathname }) => pathname.endsWith('/graph'))
        .map(({ search }) => search)
    expect(graphQueries()).toEqual(['?limit=50&depth=2'])
    expect(wrapper.findAll('svg .edge[data-kind="factual"]')).toHaveLength(2)
    expect(wrapper.find('svg .edge[data-kind="derived"]').exists()).toBe(false)
    expect(wrapper.find('svg .edge[data-kind="hypothesis"]').exists()).toBe(
      false,
    )

    await action('Список')
    expect(wrapper.get('#graph-edges').text()).toBe('Связи')
    const nodes = () =>
      wrapper.findAll('section[aria-labelledby="graph-nodes"] button')
    const links = () =>
      wrapper.findAll('section[aria-labelledby="graph-edges"] button')
    const [derived, hypotheses] = wrapper.findAll('input[type="checkbox"]')
    expect(links()).toHaveLength(2)
    expect(nodes()).toHaveLength(3)

    await derived!.setValue(true)
    await flushPromises()
    expect(graphQueries().at(-1)).toBe('?limit=50&depth=2&include_derived=true')
    expect(links().map((link) => link.text().split(' · ')[0])).toEqual([
      'Факт',
      'Факт',
      'Вычисленная связь',
    ])
    await action('Вычисленная связь ·')
    expect(wrapper.text()).toContain('Правило shared_organization · версия 1')
    expect(wrapper.text()).toContain('подтверждённая роль в одной организации')
    const facts = wrapper
      .get('.edge-details')
      .findAll('button')
      .filter((button) => button.text().startsWith('Открыть факт:'))
    expect(facts.map((button) => button.text())).toEqual([
      'Открыть факт: Ирина Волкова → Организация Восток · Роль в организации',
      'Открыть факт: Павел Соколов → Организация Восток · Роль в организации',
    ])
    await facts[0]!.trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query.selected).toBe(
      `factual:${relationship}`,
    )
    expect(wrapper.text()).toContain('Утверждения источников')
    expect(wrapper.text()).toContain('12.5000 %')
    await action('Доказательство')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
    expect(wrapper.text()).toContain('Скачать оригинал')

    await action('Вычисленная связь ·')
    await action('Открыть факт: Павел Соколов')
    expect(router.currentRoute.value.query.selected).toBe(
      `factual:${otherRelationship}`,
    )
    expect(
      request.mock.calls.some(
        ([input]) =>
          String(input) === `/api/v1/relationships/${otherRelationship}`,
      ),
    ).toBe(true)
    await action('Доказательство')
    expect(wrapper.text()).toContain('Подтверждение роли Павла Соколова')

    await derived!.setValue(false)
    await flushPromises()
    await hypotheses!.setValue(true)
    await flushPromises()
    expect(graphQueries().at(-1)).toBe(
      '?limit=50&depth=2&include_hypotheses=true',
    )
    await action('Гипотеза ·')
    expect(wrapper.text()).toContain('Ограничения гипотезы')
    expect(wrapper.text()).toContain(
      'Роли в общей организации могли пересекаться',
    )
    expect(wrapper.text()).toContain(
      'Для одной роли отсутствуют датированные основания.',
    )
    expect(wrapper.text()).toContain('Доказательства оснований')
    expect(links().map((link) => link.text().split(' · ')[0])).toEqual([
      'Факт',
      'Факт',
      'Гипотеза',
    ])
    expect(nodes()).toHaveLength(3)
    expect(
      request.mock.calls.some(
        ([, options]) =>
          options?.method !== undefined && options.method !== 'GET',
      ),
    ).toBe(false)

    await derived!.setValue(true)
    await flushPromises()
    expect(graphQueries().at(-1)).toBe(
      '?limit=50&depth=2&include_derived=true&include_hypotheses=true',
    )
    expect(links()).toHaveLength(4)
    expect(wrapper.get('#graph-edge-title').text()).toContain('Гипотеза')
  })

  it('открывает доказательство вычисленной связи с основанием только на утверждениях', async () => {
    const graph = syntheticAnalysis()
    graph.derived_edges[0]!.supporting_relationship_ids = []
    request.mockImplementation(async (input) => responseFor(input, graph))
    await open('graph?view=list&derived=1')
    await action('Вычисленная связь ·')
    expect(wrapper.text()).toContain('Доказательства оснований')
    await action('Доказательство')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
  })

  it('оставляет доказательства доступными, если опорного ребра нет в текущем снимке', async () => {
    const graph = syntheticAnalysis()
    graph.factual_edges.pop()
    request.mockImplementation(async (input) => responseFor(input, graph))
    await open('graph?view=list&derived=1')
    await action('Вычисленная связь ·')
    expect(wrapper.text()).toContain(
      `Связь ${otherRelationship} недоступна в текущем графе.`,
    )
    const otherClaim = wrapper
      .findAll('.edge-details .claims li')
      .find((item) => item.text().includes('fixture-second-role'))
    await otherClaim!.get('button').trigger('click')
    await flushPromises()
    expect(
      request.mock.calls.some(
        ([input]) => String(input) === `/api/v1/claims/${addedClaim}/evidence`,
      ),
    ).toBe(true)
    expect(otherClaim!.text()).toContain('Подтверждение роли Павла Соколова')
  })

  it('сохраняет последний снимок при некорректной ссылке на опорный факт', async () => {
    const graph = syntheticAnalysis()
    request.mockImplementation(async (input) => responseFor(input, graph))
    await open('graph?view=list&derived=1')
    await action('Вычисленная связь ·')
    graph.derived_edges[0]!.supporting_relationship_ids = ['invalid-id']
    await action('Обновить граф')
    expect(wrapper.text()).toContain('Не удалось обновить граф')
    expect(wrapper.text()).toContain('Открыть факт: Ирина Волкова')
  })

  it('сохраняет страницы подтверждений и выбранный факт при возврате из карточки', async () => {
    await open('graph?view=list')
    await action('Факт ·')
    expect(wrapper.text()).toContain('12.5000 %')
    await action('Доказательство')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
    expect(wrapper.text()).toContain('Скачать оригинал')
    await action('Ещё доказательства')
    expect(wrapper.text()).toContain('second fixture')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
    await action('Карточка')
    await action('Граф')
    expect(wrapper.get('#graph-edge-title').text()).toContain('Факт')
    expect(router.currentRoute.value.query.view).toBe('list')
  })

  it('сохраняет выбранное ребро и открытое доказательство при обновлении и сбое', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    let update = 0
    request.mockImplementation(async (input) => {
      if (!String(input).includes(`${base}/graph?`)) return responseFor(input)
      update++
      if (update === 3) return new Response(null, { status: 503 })
      if (update === 4)
        return responseFor(input, snapshot({ factual_edges: [] }))
      const current = snapshot({
        state_version: update,
        incomplete: true,
        unavailable_sources: update === 2 ? ['kase'] : [],
      })
      if (update === 2) {
        current.nodes.push({
          entity: {
            ...organizationSummary,
            id: record,
            display_name: 'Новый участник',
          },
          depth: 2,
          root: false,
          evidence: [],
        })
      }
      return responseFor(input, current)
    })
    await open('graph?view=list')
    await action('Факт ·')
    await action('Доказательство')
    await vi.advanceTimersByTimeAsync(5000)
    expect(wrapper.text()).toContain('kase')
    expect(wrapper.text()).toContain('Новый участник')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
    await vi.advanceTimersByTimeAsync(5000)
    expect(wrapper.text()).toContain('Не удалось обновить граф')
    expect(wrapper.get('#graph-edge-title').text()).toContain('Факт')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
    await action('Повторить')
    expect(wrapper.text()).toContain('В текущем графе нет связей')
    expect(wrapper.find('#graph-edge-title').exists()).toBe(false)
    expect(router.currentRoute.value.query.selected).toBeUndefined()
  })

  it('показывает загрузку, первоначальную ошибку с повтором и пустой результат в обоих представлениях', async () => {
    let finish!: (response: Response) => void
    request.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve
        }),
    )
    request.mockImplementationOnce(async () =>
      Response.json(snapshot({ nodes: [], factual_edges: [] })),
    )
    await open('graph')
    expect(wrapper.text()).toContain('Загружаем граф расследования')
    finish(new Response(null, { status: 503 }))
    await flushPromises()
    expect(wrapper.text()).toContain('Граф недоступен')
    await action('Список')
    expect(wrapper.text()).toContain('Граф недоступен')
    await action('Повторить')
    expect(wrapper.text()).toContain('В графе пока нет карточек')
    await action('Схема')
    expect(wrapper.text()).toContain('В графе пока нет карточек')
  })

  it('сохраняет открытое доказательство со второй страницы при изменении краткого списка', async () => {
    let updated = false
    let fail = false
    const added = {
      ...evidence,
      claim_id: addedClaim,
      evidence_url: `/api/v1/claims/${addedClaim}/evidence`,
      source_code: 'new fixture',
    }
    request.mockImplementation(async (input) => {
      const { pathname, searchParams } = new URL(
        String(input),
        'http://localhost',
      )
      if (updated && pathname.endsWith('/graph')) {
        return responseFor(
          input,
          snapshot({
            state_version: 2,
            factual_edges: [{ ...factual, evidence: [added, evidence] }],
          }),
        )
      }
      if (updated && pathname.endsWith(`/relationships/${relationship}`)) {
        if (fail) return new Response(null, { status: 503 })
        if (!searchParams.has('cursor')) {
          const first = await responseFor(input).json()
          return Response.json({
            ...first,
            evidence: [added],
            next_cursor: addedClaim,
          })
        }
        if (searchParams.get('cursor') === addedClaim) {
          const first = await responseFor(input).json()
          return Response.json({
            ...first,
            evidence: [evidence],
            next_cursor: claim,
          })
        }
      }
      return responseFor(input)
    })
    await open('graph?view=list')
    await action('Факт ·')
    await action('Ещё доказательства')
    const second = wrapper
      .findAll('.claims li')
      .find((row) => row.text().includes('second fixture'))!
    await second.get('button').trigger('click')
    await flushPromises()
    expect(second.text()).toContain('Фрагмент из оригинала')
    updated = true
    fail = true
    await action('Обновить граф')
    expect(wrapper.text()).toContain('Не удалось загрузить подтверждения связи')
    expect(second.text()).toContain('Фрагмент из оригинала')
    fail = false
    await action('Повторить')
    expect(wrapper.text()).toContain('new fixture')
    const retained = wrapper
      .findAll('.claims li')
      .find((row) => row.text().includes('second fixture'))!
    expect(retained.text()).toContain('Фрагмент из оригинала')
  })

  it('замедляет опрос неполного графа с неизменной версией', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    request.mockImplementation(async (input) =>
      responseFor(input, snapshot({ incomplete: true })),
    )
    await open('graph')
    await vi.advanceTimersByTimeAsync(5000)
    expect(request).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(5000)
    expect(request).toHaveBeenCalledTimes(2)
    await action('Обновить граф')
    expect(request).toHaveBeenCalledTimes(3)
    await vi.advanceTimersByTimeAsync(5000)
    expect(request).toHaveBeenCalledTimes(3)
  })

  it('обновляет полные подтверждения вручную и по опросу при неизменной версии и сводке', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    const summary = [
      {
        ...evidence,
        claim_id: addedClaim,
        evidence_url: `/api/v1/claims/${addedClaim}/evidence`,
      },
      evidence,
      {
        ...evidence,
        claim_id: secondClaim,
        evidence_url: `/api/v1/claims/${secondClaim}/evidence`,
      },
    ]
    let update = 0
    request.mockImplementation(async (input) => {
      const { pathname } = new URL(String(input), 'http://localhost')
      if (pathname.endsWith('/graph')) {
        return responseFor(
          input,
          snapshot({
            factual_edges: [{ ...factual, evidence: summary }],
            incomplete: true,
          }),
        )
      }
      if (pathname.endsWith(`/relationships/${relationship}`)) {
        const page = await responseFor(input).json()
        return Response.json({
          ...page,
          next_cursor: null,
          evidence: update
            ? [
                ...summary,
                {
                  ...evidence,
                  claim_id: record,
                  evidence_url: `/api/v1/claims/${record}/evidence`,
                  source_code: `new fixture ${update}`,
                },
              ]
            : summary,
        })
      }
      return responseFor(input)
    })
    await open('graph?view=list')
    await action('Факт ·')
    await wrapper.findAll('.claims button')[1]!.trigger('click')
    await flushPromises()
    update = 1
    await action('Обновить граф')
    expect(wrapper.text()).toContain('new fixture 1')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
    update = 2
    await vi.advanceTimersByTimeAsync(10_000)
    expect(wrapper.text()).toContain('new fixture 2')
    expect(wrapper.text()).toContain('Фрагмент из оригинала')
  })

  it('возвращает к карточке корня, когда прежнего узла больше нет в графе', async () => {
    let removed = false
    request.mockImplementation(async (input) =>
      responseFor(
        input,
        removed
          ? snapshot({
              state_version: 2,
              nodes: [
                { entity: personSummary, root: true, depth: 0, evidence: [] },
              ],
              factual_edges: [],
            })
          : snapshot(),
      ),
    )
    await open(`graph?entity=${organization}&selected=node:${organization}`)
    const cardLink = () =>
      wrapper.get('nav a[href*="/entities/"]').attributes('href')
    expect(cardLink()).toContain(`/entities/${organization}`)
    removed = true
    await action('Обновить граф')
    expect(router.currentRoute.value.query.selected).toBeUndefined()
    expect(router.currentRoute.value.query.entity).toBeUndefined()
    expect(cardLink()).toContain(`/entities/${person}`)
  })
})
