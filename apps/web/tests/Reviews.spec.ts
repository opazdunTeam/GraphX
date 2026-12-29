import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import App from '@/App.vue'
import { router } from '@/app/router'
import type {
  EntityDetails,
  InvestigationStatus,
  MatchReview,
  ReviewDecisionResult,
  ReviewHistoryPage,
  ReviewPage,
  ReviewRelatedEvidencePage,
} from '@/shared/api'

const cardLookup = vi.hoisted(() => ({ enabled: false }))
vi.mock('@/shared/ui/useInvestigationCard', async (importOriginal) => {
  const actual =
    await importOriginal<typeof import('@/shared/ui/useInvestigationCard')>()
  return {
    useInvestigationCard: (
      ...args: Parameters<typeof actual.useInvestigationCard>
    ) =>
      cardLookup.enabled
        ? actual.useInvestigationCard(...args)
        : { value: undefined },
  }
})

const request = vi.hoisted(() => {
  const mock = vi.fn<typeof fetch>()
  vi.stubGlobal('fetch', mock)
  return mock
})

const investigationId = '10000000-0000-4000-8000-000000000035'
const reviewId = '20000000-0000-4000-8000-000000000035'
const candidateId = '30000000-0000-4000-8000-000000000035'
const recordId = '40000000-0000-4000-8000-000000000035'
const entityId = '50000000-0000-4000-8000-000000000035'
const claimId = '60000000-0000-4000-8000-000000000035'
const timestamp = '2026-11-28T08:30:00Z'
const statusPath = `/investigations/${investigationId}/status`
const listPath = `/investigations/${investigationId}/reviews`
const detailPath = `/reviews/${reviewId}`
const entityPath = `/investigations/${investigationId}/entities/${entityId}`

const record = {
  id: recordId,
  record_type: 'person',
  display_name: 'Первоначальное Имя',
  source_code: 'fixture',
  external_id: '0012',
}
const detail: MatchReview = {
  id: reviewId,
  investigation_id: investigationId,
  lock_version: 7,
  status: 'open',
  created_at: timestamp,
  updated_at: timestamp,
  algorithm_version: 'entity-resolution/4',
  source_record: {
    ...record,
    attributes: [
      {
        predicate: 'identifier',
        raw_value: 'GB00012',
        display_value: 'GB00012',
        normalized_value: '12',
        value: '12',
        identifier_type: 'registry',
        jurisdiction: 'GB',
        claim_id: claimId,
        evidence_url: `/api/v1/claims/${claimId}/evidence`,
      },
      {
        predicate: 'identifier:account',
        raw_value: '\u0085',
        normalized_value: '0007',
        value: '0007',
        identifier_type: 'account',
        claim_id: '60000000-0000-4000-8000-000000000037',
        evidence_url:
          '/api/v1/claims/60000000-0000-4000-8000-000000000037/evidence',
      },
      {
        predicate: 'identifier:tax',
        raw_value: 9007199254740992,
        normalized_value: null,
        value: 9007199254740992,
        display_value: '9007199254740993',
        identifier_type: 'tax',
        claim_id: '60000000-0000-4000-8000-000000000036',
        evidence_url:
          '/api/v1/claims/60000000-0000-4000-8000-000000000036/evidence',
      },
    ],
  },
  decision: null,
  candidates: [
    {
      id: candidateId,
      entity: {
        id: entityId,
        type: 'person',
        display_name: 'Возможный кандидат',
        status: 'active',
      },
      recommendation: 'reject',
      score: 0.79,
      features: [
        {
          code: 'exact_name',
          label: 'Совпадение имени',
          strength: 'weak',
          outcome: 'match',
          explanation: 'Сравнение после нормализации',
        },
      ],
      conflicts: [
        {
          code: 'conflicting_date_of_birth',
          blocking: true,
          explanation: 'Разные даты рождения',
        },
      ],
    },
  ],
}

function status(
  stage: InvestigationStatus['stage'],
  pending_review_count: number,
) {
  return Response.json({
    id: investigationId,
    stage,
    status: 'running',
    state_version: 1,
    progress: { active_jobs: 0, known_jobs: 0, terminal_jobs: 0 },
    partial_result: { succeeded_jobs: 0, sources_with_results: 0 },
    sources: [],
    pending_review_count,
    requires_action: pending_review_count !== 0,
    reviews_url: pending_review_count ? `/api/v1${listPath}` : null,
    source_actions: [],
    updated_at: timestamp,
  } satisfies InvestigationStatus)
}

function problem(code: string, status = 409) {
  return Response.json(
    {
      type: 'about:blank',
      title: 'Conflict',
      detail: 'Conflict',
      status,
      code,
    },
    { status, headers: { 'Content-Type': 'application/problem+json' } },
  )
}

function decisionResult(candidate: string | null, version = 8) {
  return Response.json({
    review: {
      ...detail,
      status: 'decided',
      lock_version: version,
      decision: {
        id: recordId,
        entity_id: entityId,
        created_at: timestamp,
        reason: null,
        ...(candidate === null
          ? ({ decision: 'none_of_above', candidate_id: null } as const)
          : ({
              decision: 'select_candidate',
              candidate_id: candidate,
            } as const)),
      },
    },
    resolved_entity_id: entityId,
    enrichment_scheduled: true,
  } satisfies ReviewDecisionResult)
}

function decisionRequest(call: number) {
  const [url, options] = request.mock.calls[call]!
  expect(url).toBe(`/api/v1${detailPath}/decision`)
  expect(options?.method).toBe('POST')
  const key = new Headers(options?.headers).get('Idempotency-Key')
  expect(key).toMatch(/^[\da-f-]{36}$/)
  return { key, body: JSON.parse(String(options?.body)) }
}

describe('review flow', () => {
  let wrapper: ReturnType<typeof mount>

  beforeEach(() => {
    cardLookup.enabled = false
    request.mockReset()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
  })

  afterEach(() => {
    wrapper?.unmount()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  async function open(path: string) {
    await router.push(path)
    wrapper = mount(App, { global: { plugins: [router] } })
    await flushPromises()
  }

  it('reopens a decided review with refreshed candidates and keeps its history and evidence visible', async () => {
    const saved: ReviewDecisionResult = await decisionResult(candidateId).json()
    const reason = 'Запись относится к другому человеку'
    const reopened: MatchReview = {
      ...detail,
      lock_version: 10,
      decision_history: [
        {
          id: recordId,
          decision: 'select_candidate',
          entity_id: entityId,
          supersedes_decision_id: null,
          created_at: timestamp,
          reason: null,
        },
        {
          id: candidateId,
          decision: 'revert',
          entity_id: null,
          supersedes_decision_id: recordId,
          created_at: timestamp,
          reason,
        },
      ],
    }
    request
      .mockResolvedValueOnce(Response.json(saved.review))
      .mockRejectedValueOnce(new TypeError('network failure'))
      .mockResolvedValueOnce(Response.json(reopened))
    await open(detailPath)
    await wrapper.get('button.secondary-action').trigger('click')
    const confirm = wrapper.get<HTMLButtonElement>(
      '.revert-form button[type=submit]',
    )
    await wrapper.get('textarea').setValue('\u0085')
    expect(confirm.element.disabled).toBe(true)
    await wrapper.get('textarea').setValue(reason)
    expect(confirm.element.disabled).toBe(false)
    await wrapper.get('.revert-form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('Повторите отправку')
    await wrapper.get('.revert-form').trigger('submit')
    await flushPromises()
    const [, first, replay] = request.mock.calls
    expect(first?.[0]).toBe(`/api/v1${detailPath}/decision/revert`)
    expect(JSON.parse(String(first?.[1]?.body))).toEqual({
      expected_version: 8,
      reason,
    })
    const key = new Headers(first?.[1]?.headers).get('Idempotency-Key')
    expect(key).toMatch(/^[\da-f-]{36}$/)
    expect(new Headers(replay?.[1]?.headers).get('Idempotency-Key')).toBe(key)
    expect(wrapper.get('#decision-reverted').text()).toContain(
      'Проверка снова открыта',
    )
    expect(wrapper.get('.decision-history').text()).toContain(reason)
    expect(wrapper.get('.review-attributes').text()).toContain('GB00012')
    expect(wrapper.find('input[value="none_of_above"]').exists()).toBe(true)
    expect(wrapper.find('.decision-result').exists()).toBe(false)
  })

  it('reloads a stale revert and requires a fresh confirmation', async () => {
    const saved: ReviewDecisionResult = await decisionResult(candidateId).json()
    const changed: ReviewDecisionResult = await decisionResult(null, 10).json()
    request
      .mockResolvedValueOnce(Response.json(saved.review))
      .mockResolvedValueOnce(problem('STALE_REVIEW_VERSION'))
      .mockResolvedValueOnce(Response.json(changed.review))
    await open(detailPath)
    await wrapper.get('button.secondary-action').trigger('click')
    await wrapper.get('textarea').setValue('Старое решение')
    await wrapper.get('.revert-form').trigger('submit')
    await flushPromises()
    expect(request.mock.calls[2]?.[0]).toBe(`/api/v1${detailPath}`)
    expect(wrapper.get('.decision-result').text()).toContain(
      'Создана новая карточка',
    )
    expect(wrapper.find('.revert-form').exists()).toBe(false)
    await wrapper.get('button.secondary-action').trigger('click')
    expect(wrapper.get<HTMLTextAreaElement>('textarea').element.value).toBe('')
  })

  it('keeps the revert error title when the refreshed review is already open', async () => {
    const saved: ReviewDecisionResult = await decisionResult(candidateId).json()
    request
      .mockResolvedValueOnce(Response.json(saved.review))
      .mockResolvedValueOnce(problem('STALE_REVIEW_VERSION'))
      .mockResolvedValueOnce(Response.json({ ...detail, lock_version: 9 }))
    await open(detailPath)
    await wrapper.get('button.secondary-action').trigger('click')
    await wrapper.get('textarea').setValue('Старое решение')
    await wrapper.get('.revert-form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain(
      'Не удалось отменить решение',
    )
    expect(wrapper.find('.decision-result').exists()).toBe(false)
  })

  it('keeps archive evidence visible without offering a new match', async () => {
    request.mockResolvedValueOnce(
      Response.json({ ...detail, source_active: false }),
    )
    await open(detailPath)
    expect(wrapper.text()).toContain('архивному результату обработки')
    expect(wrapper.get('.review-attributes').text()).toContain('GB00012')
    expect(wrapper.find('input[value="none_of_above"]').exists()).toBe(false)
  })

  it('keeps a reopened review readable when its investigation has ended', async () => {
    request.mockResolvedValueOnce(
      Response.json({
        ...detail,
        source_active: true,
        investigation_running: false,
      }),
    )
    await open(detailPath)
    expect(wrapper.text()).toContain('Расследование завершилось')
    expect(wrapper.get('.review-attributes').text()).toContain('GB00012')
    expect(wrapper.find('input[value="none_of_above"]').exists()).toBe(false)
  })

  it('loads older decision pages without growing the rendered history', async () => {
    type Entry = ReviewHistoryPage['items'][number]
    const latest: Entry = {
      id: recordId,
      decision: 'revert',
      entity_id: null,
      supersedes_decision_id: candidateId,
      created_at: timestamp,
      reason: 'Последняя отмена',
    }
    const older: Entry = {
      id: candidateId,
      decision: 'select_candidate',
      entity_id: entityId,
      supersedes_decision_id: reviewId,
      created_at: timestamp,
      reason: 'Предыдущее решение',
    }
    const oldest: Entry = {
      id: reviewId,
      decision: 'none_of_above',
      entity_id: entityId,
      supersedes_decision_id: null,
      created_at: timestamp,
      reason: 'Первое решение',
    }
    request
      .mockResolvedValueOnce(
        Response.json({
          ...detail,
          decision_history: [latest],
          decision_history_cursor: latest.id,
        } satisfies MatchReview),
      )
      .mockResolvedValueOnce(
        Response.json({
          items: [older],
          next_cursor: older.id,
        } satisfies ReviewHistoryPage),
      )
      .mockResolvedValueOnce(
        Response.json({
          items: [oldest],
          next_cursor: null,
        } satisfies ReviewHistoryPage),
      )
    await open(detailPath)
    const history = wrapper.get('.decision-history')
    await history.get('summary').trigger('click')
    expect(history.text()).toContain(latest.reason)
    await history.get('button').trigger('click')
    await flushPromises()
    expect(request.mock.calls[1]?.[0]).toBe(
      `/api/v1${detailPath}/history?cursor=${latest.id}`,
    )
    expect(history.text()).toContain(older.reason)
    expect(history.text()).not.toContain(latest.reason)
    await history.get('button').trigger('click')
    await flushPromises()
    expect(request.mock.calls[2]?.[0]).toBe(
      `/api/v1${detailPath}/history?cursor=${older.id}`,
    )
    expect(history.text()).toContain(oldest.reason)
    expect(history.text()).not.toContain(older.reason)
    await history.get('button').trigger('click')
    expect(history.text()).toContain(latest.reason)
  })

  it('opens the evidence of a superseded relationship from its object review with no attributes', async () => {
    const saved: ReviewDecisionResult = await decisionResult(null).json()
    const reason = 'Не та организация'
    const evidenceUrl = `/api/v1/claims/${claimId}/evidence`
    const rawRecord = { ...record, record_type: 'organization', attributes: [] }
    request
      .mockResolvedValueOnce(
        Response.json({
          ...saved.review,
          source_record: rawRecord,
          has_related_evidence: true,
          source_active: false,
        }),
      )
      .mockResolvedValueOnce(
        Response.json({
          ...detail,
          source_record: rawRecord,
          has_related_evidence: true,
          source_active: false,
          lock_version: 9,
          decision_history: [
            {
              id: candidateId,
              decision: 'revert',
              entity_id: null,
              supersedes_decision_id: recordId,
              reason,
              created_at: timestamp,
            },
          ],
        } satisfies MatchReview),
      )
      .mockResolvedValueOnce(
        Response.json({
          items: [
            {
              claim_id: claimId,
              kind: 'relationship',
              predicate: 'organization_role',
              evidence_url: evidenceUrl,
            },
          ],
          next_cursor: null,
        } satisfies ReviewRelatedEvidencePage),
      )
      .mockResolvedValueOnce(
        Response.json({
          claim: {
            id: claimId,
            kind: 'relationship',
            subject_source_record_id: candidateId,
            object_source_record_id: recordId,
            raw_value: 'Director',
          },
          source_record: { ...record, id: candidateId },
          evidence_locator: { json_pointer: '/role' },
          artifact: {
            id: recordId,
            byte_size: 4,
            content_url: `/api/v1/artifacts/${recordId}/content`,
          },
        }),
      )
    await open(detailPath)
    await wrapper.get('button.secondary-action').trigger('click')
    expect(wrapper.get('.revert-form').text()).toContain('архивной записи')
    expect(wrapper.get('.revert-form').text()).not.toContain(
      'выбрать карточку заново',
    )
    await wrapper.get('textarea').setValue(reason)
    await wrapper.get('.revert-form').trigger('submit')
    await flushPromises()
    expect(wrapper.find('.review-attributes').exists()).toBe(false)
    const related = wrapper.get('[aria-labelledby="related-evidence-title"]')
    await related.get('button').trigger('click')
    await flushPromises()
    expect(request.mock.calls[2]?.[0]).toBe(
      `/api/v1${detailPath}/related-evidence`,
    )
    await related.get('button[aria-expanded]').trigger('click')
    await flushPromises()
    expect(request.mock.calls[3]?.[0]).toBe(evidenceUrl)
    expect(related.text()).toContain('Director')
    expect(related.text()).toContain('/role')
  })

  it('shows a loading error when required entity time metadata is missing', async () => {
    request.mockResolvedValueOnce(
      Response.json({
        id: entityId,
        type: 'organization',
        display_name: 'GraphX Ltd',
        names: [],
        identifiers: [],
        attributes: [
          { claim_id: claimId, predicate: 'registered_city', temporal: null },
        ],
      }),
    )
    await open(entityPath)
    expect(wrapper.get('[role="alert"]').text()).toContain(
      'Не удалось загрузить карточку сущности.',
    )
  })

  it('keeps entity claims visible when their original cannot be opened', async () => {
    const temporal: EntityDetails['attributes'][number]['temporal'] = {
      valid_from: null,
      valid_to: null,
      valid_from_precision: 'unknown',
      valid_to_precision: 'unknown',
      temporal_basis: 'unknown',
      snapshot_at: null,
    }
    const evidenceUrl = `/api/v1/claims/${claimId}/evidence`
    const contentUrl = `/api/v1/artifacts/${recordId}/content`
    const attribute = {
      predicate: 'registered_city',
      value: 'London',
      claim_id: claimId,
      source_code: 'fixture',
      temporal: {
        ...temporal,
        valid_from: '2025-01-01',
        valid_from_precision: 'year' as const,
        temporal_basis: 'explicit' as const,
      },
      evidence_url: evidenceUrl,
    }
    request
      .mockResolvedValueOnce(
        Response.json({
          id: entityId,
          type: 'organization',
          display_name: 'GraphX Ltd',
          status: 'active',
          created_at: timestamp,
          updated_at: timestamp,
          names: [],
          identifiers: [
            {
              type: 'registry',
              value: '0012',
              issuer: 'Companies House',
              jurisdiction: 'GB',
              claim_id: candidateId,
              evidence_url: '',
            },
          ],
          attributes: [
            attribute,
            {
              ...attribute,
              value: 'Edinburgh',
              claim_id: reviewId,
              evidence_url: `/api/v1/claims/${reviewId}/evidence`,
              temporal: {
                ...temporal,
                snapshot_at: '2026-03-04T00:00:00Z',
                temporal_basis: 'snapshot',
              },
            },
            {
              ...attribute,
              predicate: 'name',
              value: 'Source Only',
              claim_id: recordId,
              evidence_url: '',
            },
          ],
        } satisfies EntityDetails),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            claim: {
              id: claimId,
              subject_source_record_id: recordId,
              raw_value: 'original-number',
            },
            source_record: record,
            evidence_locator: { json_pointer: '/city' },
            artifact: { id: recordId, byte_size: 4, content_url: contentUrl },
          }).replace('"original-number"', '9007199254740993'),
          {
            headers: { 'Content-Type': 'application/json' },
          },
        ),
      )
      .mockResolvedValueOnce(problem('ARTIFACT_NOT_FOUND', 404))
      .mockResolvedValueOnce(
        Response.json({
          claim: {
            id: reviewId,
            subject_source_record_id: recordId,
            raw_value: '\t',
            normalized_value: 'Edinburgh',
          },
          source_record: record,
          evidence_locator: { json_pointer: '/city' },
          artifact: { id: recordId, byte_size: 4, content_url: contentUrl },
        }),
      )
      .mockResolvedValueOnce(status('enrichment', 0))
    await open(entityPath)
    for (const value of [
      'GraphX Ltd',
      'Companies House',
      'GB',
      'London',
      'Edinburgh',
      'Доказательство недоступно.',
      'Начало периода: 2025',
      'Снимок на 2026-03-04T00:00:00Z',
    ]) {
      expect(wrapper.text()).toContain(value)
    }
    expect(wrapper.get('[aria-labelledby="entity-names"]').text()).toContain(
      'Source Only',
    )
    expect(
      wrapper.get('[aria-labelledby="entity-attributes"]').text(),
    ).not.toContain('Source Only')
    await wrapper.get('button[aria-expanded]').trigger('click')
    await flushPromises()
    expect(request.mock.calls[1]?.[0]).toBe(evidenceUrl)
    expect(wrapper.text()).toContain('9007199254740993')
    expect(wrapper.text()).toContain('/city')
    await wrapper.get('.evidence-details button').trigger('click')
    await flushPromises()
    expect(request.mock.calls[2]?.[0]).toBe(contentUrl)
    expect(wrapper.get('.evidence-details [role="alert"]').text()).toBe(
      'Оригинал не найден.',
    )
    expect(wrapper.text()).toContain('Edinburgh')
    await wrapper.findAll('button[aria-expanded]')[1]!.trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.evidence-details')[1]?.text()).toContain(
      'Исходное значениеНет данных',
    )
    await wrapper.get(`a[href="${statusPath}"]`).trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(statusPath)
    expect(wrapper.find(`a[href="${entityPath}"]`).exists()).toBe(false)
  })

  it('navigates from status to summaries, paginates, loads detail and leaves it open', async () => {
    const summary: ReviewPage['items'][number] = {
      id: reviewId,
      investigation_id: investigationId,
      status: 'open',
      lock_version: 7,
      candidate_count: 2,
      source_record: record,
      created_at: timestamp,
      updated_at: timestamp,
    }
    request
      .mockResolvedValueOnce(status('subject_resolution', 1))
      .mockResolvedValueOnce(
        Response.json({
          items: [summary],
          next_cursor: 'cursor+1',
        } satisfies ReviewPage),
      )
      .mockResolvedValueOnce(
        Response.json({
          items: [{ ...summary, id: entityId, status: 'decided' }],
          next_cursor: 'decided-cursor',
        } satisfies ReviewPage),
      )
      .mockResolvedValueOnce(
        Response.json({
          items: [{ ...summary, id: recordId, source_active: false }],
          next_cursor: null,
        } satisfies ReviewPage),
      )
      .mockResolvedValueOnce(
        Response.json({
          items: [{ ...summary, id: candidateId, status: 'decided' }],
          next_cursor: null,
        } satisfies ReviewPage),
      )
      .mockResolvedValueOnce(
        Response.json({
          ...detail,
          candidates: [
            detail.candidates[0],
            {
              ...detail.candidates[0],
              id: entityId,
              entity: { ...detail.candidates[0]!.entity, type: 'organization' },
            },
          ],
        }),
      )
      .mockResolvedValueOnce(status('subject_resolution', 1))
    await open(statusPath)
    expect(wrapper.text()).toContain('Открытых проверок: 1')
    const reviewAction = wrapper.get(`.next-action a[href="${listPath}"]`)
    expect(reviewAction.classes()).toContain('outlined-action')
    await reviewAction.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain(record.display_name)
    expect(wrapper.text()).not.toContain('GB00012')
    const groups = wrapper.findAll('.review-section')
    expect(groups.map((group) => group.get('h2').text())).toEqual([
      'Ожидают решения',
      'Решение принято',
    ])
    const openReviews = wrapper.get('[aria-labelledby="reviews-open"]')
    const decidedReviews = wrapper.get('[aria-labelledby="reviews-decided"]')
    expect(openReviews.get('.review-card').attributes('href')).toBe(detailPath)
    expect(decidedReviews.get('.review-card').attributes('href')).toBe(
      `/reviews/${entityId}`,
    )
    expect(request.mock.calls.slice(1, 3).map(([url]) => url)).toEqual([
      `/api/v1${listPath}?status=open`,
      `/api/v1${listPath}?status=decided`,
    ])
    await openReviews.get('button').trigger('click')
    await flushPromises()
    expect(request.mock.calls[3]?.[0]).toBe(
      `/api/v1${listPath}?status=open&cursor=cursor%2B1`,
    )
    expect(openReviews.findAll('.review-card')).toHaveLength(2)
    expect(openReviews.get(`a[href="/reviews/${recordId}"]`).text()).toContain(
      'Архивная запись',
    )
    expect(decidedReviews.findAll('.review-card')).toHaveLength(1)
    await decidedReviews.get('button').trigger('click')
    await flushPromises()
    expect(request.mock.calls[4]?.[0]).toBe(
      `/api/v1${listPath}?status=decided&cursor=decided-cursor`,
    )
    expect(decidedReviews.findAll('.review-card')).toHaveLength(2)
    const reviewCard = wrapper.get(`.review-card[href="${detailPath}"]`)
    await reviewCard.get('dd').trigger('click')
    await flushPromises()
    expect(request.mock.calls[5]?.[0]).toBe(`/api/v1${detailPath}`)
    for (const value of [
      'GB00012',
      '0007',
      'Нормализованное значение',
      '9007199254740993',
      'Юрисдикция: GB',
      'fixture',
      '0012',
      'Совпадение имени',
      'Разные даты рождения',
      'Требует ручной проверки',
      'Сравнение после нормализации',
    ]) {
      expect(wrapper.text()).toContain(value)
    }
    const candidates = wrapper.findAll('.candidate')
    expect(candidates).toHaveLength(2)
    for (const candidate of candidates) {
      expect(candidate.findAll('.matching-signals li')).toHaveLength(1)
      expect(candidate.text()).not.toContain('0.79')
    }
    expect(wrapper.find('.review-attributes button').text()).toBe(
      'Доказательство',
    )
    expect(
      wrapper.get(`input[value="${entityId}"]`).attributes('disabled'),
    ).toBeDefined()
    expect(
      wrapper.get('button[type="submit"]').attributes('disabled'),
    ).toBeDefined()
    await wrapper.get(`a[href="${statusPath}"]`).trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(statusPath)
    expect(
      request.mock.calls.every(([, options]) => options?.method !== 'POST'),
    ).toBe(true)
  })

  it.each([
    [claimId, 3, 'Доказательство и основание выбора типа'],
    ['60000000-0000-4000-8000-000000000038', 4, 'Основание выбора типа'],
  ])(
    'shows the ICIJ type basis once for claim %s',
    async (basisId, count, label) => {
      request.mockResolvedValueOnce(
        Response.json({
          ...detail,
          source_record: {
            ...detail.source_record,
            source_code: 'icij',
            record_type: 'Officer',
            confirmed_officer_type: 'person',
            officer_type_basis_claim_id: basisId,
          },
        }),
      )
      await open(detailPath)
      const buttons = wrapper
        .get('section[aria-labelledby="record-title"]')
        .findAll('button')
      expect(buttons).toHaveLength(count)
      expect(buttons.filter((button) => button.text() === label)).toHaveLength(
        1,
      )
    },
  )

  it('shows the source name once and keeps its evidence and ticker', async () => {
    const name = 'АО «Казатомпром»'
    request.mockResolvedValueOnce(
      Response.json({
        ...detail,
        source_record: {
          ...detail.source_record,
          source_code: 'kase',
          record_type: 'organization',
          external_id: 'KZAP',
          display_name: name,
          attributes: [
            {
              predicate: 'name',
              display_value: name,
              value: name,
              claim_id: claimId,
              evidence_url: `/api/v1/claims/${claimId}/evidence`,
            },
          ],
        },
        candidates: [
          {
            ...detail.candidates[0]!,
            entity: { ...detail.candidates[0]!.entity, type: 'organization' },
          },
        ],
      }),
    )
    await open(detailPath)
    const source = wrapper.get('section[aria-labelledby="record-title"]')
    expect(source.text().split(name)).toHaveLength(2)
    expect(source.text()).toMatch(/KASE\s+· тикер «KZAP»/)
    expect(source.get('.review-attributes button').text()).toBe(
      'Доказательство',
    )
    expect(wrapper.get('.new-card-choice').text()).toContain(
      'Уже есть карточка с таким именем.',
    )
  })

  it('offers the existing cards for repeated KASE evidence without creating another', async () => {
    const candidate = detail.candidates[0]!
    const feature = {
      code: 'repeated_kase_person',
      label: 'Тот же фрагмент документа KASE',
      strength: 'strong',
      outcome: 'match',
      explanation: 'repeated_kase_person',
    }
    request.mockResolvedValueOnce(
      Response.json({
        ...detail,
        source_record: { ...detail.source_record, source_code: 'kase' },
        candidates: [
          { ...candidate, features: [feature] },
          {
            ...candidate,
            id: recordId,
            entity: { ...candidate.entity, id: recordId },
            features: [feature],
          },
        ],
      }),
    )
    await open(detailPath)
    expect(wrapper.find('input[value="none_of_above"]').exists()).toBe(false)
    const links = wrapper.findAll('.candidate-card-link')
    expect(links).toHaveLength(2)
    expect(links[0]?.attributes('href')).not.toBe(links[1]?.attributes('href'))
  })

  it('returns to the overview without revealing the record that opened the review', async () => {
    request
      .mockResolvedValueOnce(Response.json(detail))
      .mockResolvedValueOnce(status('subject_resolution', 1))
    await open(`${detailPath}?source=fixture&record=${recordId}&derived=1`)
    const target = `${statusPath}?derived=1`
    expect(
      wrapper.findAll(`a[href="${target}"]`).map((link) => link.text()),
    ).toEqual(['Обзор', 'К статусу без решения'])
    await wrapper.get(`nav a[href="${target}"]`).trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.fullPath).toBe(target)
    expect(wrapper.find('.source-results-body').exists()).toBe(false)
  })

  it('reuses the key after a network failure and offers the saved card and overview', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    request
      .mockResolvedValueOnce(
        Response.json({
          ...detail,
          candidates: [],
          lock_version: Number.MAX_SAFE_INTEGER,
        }),
      )
      .mockRejectedValueOnce(new TypeError('network'))
      .mockResolvedValueOnce(
        Response.json({
          review: {
            ...detail,
            status: 'decided',
            decision: null,
            investigation_id: entityId,
          },
        }),
      )
      .mockResolvedValueOnce(decisionResult(null, Number.MAX_SAFE_INTEGER))
      .mockResolvedValueOnce(decisionResult(null, Number.MAX_SAFE_INTEGER + 1))
      .mockResolvedValueOnce(status('enrichment', 0))
      .mockResolvedValueOnce(status('enrichment', 0))
    await open(detailPath)
    expect(wrapper.text()).toContain('Похожих карточек не найдено')
    await wrapper.get('input[value="none_of_above"]').setValue()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain(
      'Не удалось подтвердить сохранение решения',
    )
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(decisionRequest(1)).toEqual(decisionRequest(2))
    expect(router.currentRoute.value.path).toBe(detailPath)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(decisionRequest(1)).toEqual(decisionRequest(3))
    expect(router.currentRoute.value.path).toBe(detailPath)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(decisionRequest(1)).toEqual(decisionRequest(4))
    expect(decisionRequest(1).body).toEqual({
      expected_version: Number.MAX_SAFE_INTEGER,
      decision: 'none_of_above',
      candidate_id: null,
      reason: null,
    })
    expect(router.currentRoute.value.path).toBe(detailPath)
    expect(wrapper.text()).toContain('Решение сохранено')
    expect(wrapper.get('.decision-result a').text()).toBe('Открыть карточку')
    await wrapper.get(`a[href="${statusPath}"]`).trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(statusPath)
    await vi.advanceTimersByTimeAsync(3000)
    expect(request.mock.calls.slice(5).map(([url]) => url)).toEqual(
      Array(2).fill(`/api/v1${statusPath}`),
    )
  })

  it('clears the selection on 409 and sends only a new explicit choice using the fresh version', async () => {
    const nextCandidate = { ...detail.candidates[0]!, id: entityId }
    request
      .mockResolvedValueOnce(Response.json(detail))
      .mockResolvedValueOnce(problem('STALE_REVIEW_VERSION'))
      .mockResolvedValueOnce(
        Response.json({
          ...detail,
          lock_version: 8,
          candidates: [nextCandidate],
        }),
      )
      .mockResolvedValueOnce(decisionResult(entityId, 9))
      .mockResolvedValueOnce(status('enrichment', 0))
    await open(detailPath)
    await wrapper.get(`input[value="${candidateId}"]`).setValue()
    await Promise.all([
      wrapper.get('form').trigger('submit'),
      wrapper.get('form').trigger('submit'),
    ])
    await flushPromises()
    expect(request).toHaveBeenCalledTimes(3)
    expect(decisionRequest(1).body).toEqual({
      expected_version: 7,
      decision: 'select_candidate',
      candidate_id: candidateId,
      reason: null,
    })
    expect(
      wrapper.get('button[type="submit"]').attributes('disabled'),
    ).toBeDefined()
    expect(wrapper.find(`input[value="${candidateId}"]`).exists()).toBe(false)
    await wrapper.get(`input[value="${entityId}"]`).setValue()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(decisionRequest(3).body).toEqual({
      expected_version: 8,
      decision: 'select_candidate',
      candidate_id: entityId,
      reason: null,
    })
    expect(decisionRequest(3).key).not.toBe(decisionRequest(1).key)
  })

  it('displays the server decision when another tab resolved the review', async () => {
    const decided = await decisionResult(candidateId).json()
    request
      .mockResolvedValueOnce(Response.json(detail))
      .mockResolvedValueOnce(problem('REVIEW_ALREADY_DECIDED'))
      .mockResolvedValueOnce(Response.json(decided.review))
    await open(detailPath)
    await wrapper.get('input[value="none_of_above"]').setValue()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain(
      'Запись связана с карточкой «Возможный кандидат».',
    )
    expect(wrapper.get('.decision-result a').text()).toBe('Открыть карточку')
    expect(wrapper.find('button[type="submit"]').exists()).toBe(false)
  })

  it('can retry loading a malformed successful detail response', async () => {
    request
      .mockResolvedValueOnce(Response.json({}))
      .mockResolvedValueOnce(
        Response.json({
          ...detail,
          candidates: [
            {
              ...detail.candidates[0],
              conflicts: [{ code: 'conflicting_entity_type' }],
            },
          ],
        }),
      )
      .mockResolvedValueOnce(Response.json(detail))
    await open(detailPath)
    expect(wrapper.get('[role="alert"]').text()).toContain(
      'Не удалось загрузить проверку',
    )
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain(
      'Не удалось загрузить проверку',
    )
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain(record.display_name)
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })

  it('requires a fresh read and a new choice after a rejected decision', async () => {
    request
      .mockResolvedValueOnce(Response.json(detail))
      .mockResolvedValueOnce(problem('INVALID_DECISION', 400))
      .mockRejectedValueOnce(new TypeError('network'))
      .mockResolvedValueOnce(Response.json(detail))
    await open(detailPath)
    await wrapper.get(`input[value="${candidateId}"]`).setValue()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain('Сервер отклонил выбор')
    expect(
      wrapper.get('button[type="submit"]').attributes('disabled'),
    ).toBeDefined()
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(
      wrapper.get('button[type="submit"]').attributes('disabled'),
    ).toBeDefined()
    expect(
      request.mock.calls.filter(([, options]) => options?.method === 'POST'),
    ).toHaveLength(1)
  })

  it('finds the existing card when entering directly through the review list', async () => {
    cardLookup.enabled = true
    const snapshot = await status('analysis', 0).json()
    request.mockImplementation(async (url) => {
      if (String(url).startsWith(`/api/v1${listPath}?status=`)) {
        return Response.json({ items: [], next_cursor: null })
      }
      if (url === `/api/v1${statusPath}`) {
        return Response.json({ ...snapshot, root_entity_id: entityId })
      }
      if (url === `/api/v1/entities/${entityId}`) {
        return Response.json({
          id: entityId,
          display_name: 'Карточка расследования',
          type: 'person',
          names: [],
          identifiers: [],
          attributes: [],
        })
      }
      throw new Error(`Unexpected request ${String(url)}`)
    })
    await router.push({ path: listPath, state: { resolvedEntityId: null } })
    await open(listPath)
    const cardPath = `/investigations/${investigationId}/entities/${entityId}`
    await wrapper.get(`nav a[href="${cardPath}"]`).trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(
      `/investigations/${investigationId}/entities/${entityId}`,
    )
    expect(wrapper.get('h1').text()).toBe('Карточка расследования')
  })

  it('disables the card until the investigation has a confirmed root', async () => {
    cardLookup.enabled = true
    request.mockImplementation(async (url) => {
      if (String(url).startsWith(`/api/v1${listPath}?status=`)) {
        return Response.json({ items: [], next_cursor: null })
      }
      if (url === `/api/v1${statusPath}`) return status('subject_resolution', 1)
      throw new Error(`Unexpected request ${String(url)}`)
    })
    await router.push({ path: listPath, state: { resolvedEntityId: null } })
    await open(listPath)
    expect(wrapper.get('nav [aria-disabled=true]').text()).toBe('Карточка')
    expect(wrapper.find('nav a[href*="open=card"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('Нет проверок, ожидающих решения.')
    expect(wrapper.text()).toContain('Пока нет принятых решений.')
  })
})
