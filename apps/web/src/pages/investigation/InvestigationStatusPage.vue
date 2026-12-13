<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import { isUuid, type InvestigationStatusSnapshot } from '@/shared/api'
import {
  EmptyState,
  ErrorState,
  InvestigationHeading,
  InvestigationNavigation,
  LoadingState,
} from '@/shared/ui'

import SourceRecords from './SourceRecords.vue'
import { useInvestigationStatus } from './useInvestigationStatus'

const route = useRoute()
const router = useRouter()
const { options } = router
const investigationId = computed(() => String(route.params.id))
const { snapshot, error, loading, refresh } =
  useInvestigationStatus(investigationId)
const pendingType = computed(() => snapshot.value?.pending_officer_record_id)
const showIciJ = ref<{ id: string }>()
function showOfficer() {
  const id = pendingType.value
  if (id) showIciJ.value = { id }
}
watch(investigationId, () => {
  showIciJ.value = undefined
})

const investigationLabels: Record<
  InvestigationStatusSnapshot['status'],
  string
> = {
  created: 'Создано',
  running: 'В работе',
  completed: 'Завершено',
  completed_partial: 'Завершено частично',
  failed: 'Завершено с ошибкой',
  cancelled: 'Отменено',
}

const stageLabels: Record<InvestigationStatusSnapshot['stage'], string> = {
  subject_discovery: 'Поиск субъекта',
  subject_resolution: 'Уточнение совпадений',
  enrichment: 'Сбор дополнительных данных',
  analysis: 'Анализ',
  completed: 'Завершение',
}

const sourceLabels: Record<
  InvestigationStatusSnapshot['sources'][number]['status'],
  string
> = {
  pending: 'Ожидает запуска',
  running: 'В работе',
  retry_wait: 'Ожидает повторной попытки',
  action_required: 'Требуется действие',
  succeeded: 'Сбор завершён',
  not_found: 'Ничего не найдено',
  completed_partial: 'Данные собраны частично',
  unavailable: 'Недоступен',
  failed: 'Ошибка',
  cancelled: 'Отменён',
}

const dateTimeFormat = new Intl.DateTimeFormat('ru-RU', {
  dateStyle: 'short',
  timeStyle: 'medium',
})

function formatDateTime(value: string) {
  const timestamp = Date.parse(value)
  return Number.isNaN(timestamp) ? value : dateTimeFormat.format(timestamp)
}

const resolvedEntityId = computed(() => {
  const saved = options.history.state.resolvedEntityId
  return isUuid(saved) ? saved : snapshot.value?.root_entity_id
})
const needsOfficerType = computed(
  () => !!pendingType.value && !resolvedEntityId.value,
)
watch(
  [() => route.query.open, snapshot],
  ([open, current]) => {
    if (open !== 'card' || !current || route.name !== 'investigation-status')
      return
    const entityId = current.root_entity_id ?? resolvedEntityId.value
    if (!entityId) return
    void router.replace({
      name: 'entity-detail',
      params: { id: investigationId.value, entityId },
      query: { ...route.query, open: undefined },
      state: { resolvedEntityId: entityId },
    })
  },
  { immediate: true },
)

const idle = computed(
  () =>
    snapshot.value?.status === 'running' &&
    snapshot.value.progress.active_jobs === 0,
)
const statusTone = computed(() => {
  if (needsOfficerType.value || snapshot.value?.pending_review_count)
    return 'action_required'
  if (!idle.value) return snapshot.value?.status
  return resolvedEntityId.value ? 'completed' : 'pending'
})
function sourceRevision(recordCount?: number) {
  const current = snapshot.value
  if (!current) return ''
  return [
    current.updated_at,
    current.pending_review_count,
    current.review_count,
    current.root_entity_id,
    recordCount,
  ].join('/')
}
const statusLabel = computed(() => {
  const current = snapshot.value
  if (!current) return ''
  if (current.pending_review_count || needsOfficerType.value)
    return 'Нужно ваше решение'
  if (
    current.status === 'completed' &&
    current.sources.length &&
    current.sources.every((source) => source.status === 'not_found')
  )
    return 'Записей не найдено'
  if (idle.value && resolvedEntityId.value) return 'Карточка готова'
  if (
    idle.value &&
    current.sources.some((source) => (source.record_count ?? 0) > 0)
  )
    return 'Есть записи источников'
  if (
    idle.value &&
    current.sources.length &&
    current.sources.every((source) => source.status === 'not_found')
  )
    return 'Записей не найдено'
  if (idle.value) return 'Ожидаем обновления'
  return investigationLabels[current.status]
})
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <InvestigationHeading>
      <h1 id="page-title">Статус расследования</h1>
      <p v-if="snapshot?.subject_name" class="subject-name">
        {{ snapshot.subject_name }}
      </p>
      <p
        v-if="options.history.state.acceptedInvestigationId === investigationId"
        class="launch-confirmation"
        role="status"
      >
        Расследование запущено
      </p>
    </InvestigationHeading>
    <InvestigationNavigation
      :id="investigationId"
      active="status"
      :entity-id="resolvedEntityId"
    >
      <template #graph>
        <RouterLink
          :to="{
            name: 'investigation-graph',
            params: { id: investigationId },
            query: route.query,
            state: resolvedEntityId ? { resolvedEntityId } : undefined,
          }"
        >
          Граф
        </RouterLink>
      </template>
    </InvestigationNavigation>
    <LoadingState
      v-if="loading && !snapshot && !error"
      label="Загружаем статус расследования…"
    />
    <ErrorState
      v-if="error"
      :title="snapshot ? 'Не удалось обновить прогресс' : 'Статус недоступен'"
      :description="error.description"
      :request-id="error.requestId"
      :retryable="error.retryable && !loading"
      @retry="refresh"
    />
    <template v-if="snapshot">
      <p
        v-if="route.query.open === 'card' && !resolvedEntityId"
        class="panel"
        role="status"
      >
        У расследования пока нет карточки.
      </p>
      <section
        v-if="
          snapshot.pending_review_count || needsOfficerType || resolvedEntityId
        "
        class="panel next-action"
        aria-labelledby="next-action-title"
      >
        <div>
          <h2 id="next-action-title">
            {{
              snapshot.pending_review_count
                ? 'Проверьте совпадение'
                : needsOfficerType
                  ? 'Уточните тип записи ICIJ'
                  : 'Карточка готова'
            }}
          </h2>
          <p v-if="snapshot.pending_review_count">
            Открытых проверок: {{ snapshot.pending_review_count }}.
          </p>
          <p v-else-if="needsOfficerType">
            Чтобы открыть карточку, уточните тип подходящей записи и подтвердите
            совпадение. Остальные записи можно проверить позже.
          </p>
          <p v-else>
            В карточке собраны сведения и ссылки на исходные материалы.
          </p>
        </div>
        <RouterLink
          v-if="snapshot.pending_review_count"
          class="secondary-action outlined-action"
          :to="{
            name: 'investigation-reviews',
            params: { id: investigationId },
            query: route.query,
            state: resolvedEntityId ? { resolvedEntityId } : undefined,
          }"
        >
          Проверить совпадения
        </RouterLink>
        <button
          v-else-if="needsOfficerType"
          class="primary-action"
          type="button"
          @click="showOfficer"
        >
          Уточнить тип записи
        </button>
        <RouterLink
          v-else-if="resolvedEntityId"
          class="primary-action"
          :to="{
            name: 'entity-detail',
            params: {
              id: investigationId,
              entityId: resolvedEntityId,
            },
            query: route.query,
            state: { resolvedEntityId },
          }"
        >
          Открыть карточку
        </RouterLink>
      </section>
      <div class="status-overview">
        <section class="panel progress-panel" aria-labelledby="progress-title">
          <div class="panel-heading">
            <h2 id="progress-title">Ход расследования</h2>
            <span class="status-badge" :data-status="statusTone">{{
              statusLabel
            }}</span>
          </div>
          <dl class="status-details">
            <div v-if="!idle">
              <dt>Этап</dt>
              <dd>{{ stageLabels[snapshot.stage] }}</dd>
            </div>
            <div>
              <dt>Завершено заданий</dt>
              <dd>
                {{ snapshot.progress.terminal_jobs }} из
                {{ snapshot.progress.known_jobs }}
              </dd>
            </div>
          </dl>
          <progress
            v-if="snapshot.progress.known_jobs > 0"
            class="job-progress"
            aria-label="Завершённые задания"
            :value="snapshot.progress.terminal_jobs"
            :max="snapshot.progress.known_jobs"
          />
        </section>
        <section
          v-if="snapshot.partial_result.succeeded_jobs > 0"
          class="panel result-panel"
          aria-labelledby="result-summary-title"
        >
          <h2 id="result-summary-title">Сводка сбора</h2>
          <dl class="result-metrics">
            <div>
              <dt>Заданий с результатом</dt>
              <dd>{{ snapshot.partial_result.succeeded_jobs }}</dd>
            </div>
            <div>
              <dt>Источников с результатом</dt>
              <dd>{{ snapshot.partial_result.sources_with_results }}</dd>
            </div>
          </dl>
        </section>
      </div>

      <section class="sources-section" aria-labelledby="source-status-title">
        <h2 id="source-status-title">Источники расследования</h2>
        <EmptyState
          v-if="snapshot.sources.length === 0"
          title="Источников пока нет"
        />
        <ul v-else class="source-status-list">
          <li
            v-for="source in snapshot.sources"
            :key="source.source_code"
            class="panel source-status"
            :data-source-code="source.source_code"
          >
            <h3>{{ source.source_name ?? source.source_code }}</h3>
            <dl class="status-details source-details">
              <div>
                <dt class="visually-hidden">Состояние</dt>
                <dd>
                  <span class="status-badge" :data-status="source.status">{{
                    sourceLabels[source.status]
                  }}</span>
                </dd>
              </div>
              <div v-if="source.succeeded_job_count > 0">
                <dt>Заданий с результатом</dt>
                <dd>{{ source.succeeded_job_count }}</dd>
              </div>
              <div>
                <dt>Обновлено</dt>
                <dd>
                  <time class="technical-value" :datetime="source.updated_at">
                    {{ formatDateTime(source.updated_at) }}
                  </time>
                </dd>
              </div>
              <div v-if="source.next_attempt_at">
                <dt>Следующая попытка</dt>
                <dd>
                  <time
                    class="technical-value"
                    :datetime="source.next_attempt_at"
                  >
                    {{ formatDateTime(source.next_attempt_at) }}
                  </time>
                </dd>
              </div>
              <div
                v-if="source.error_detail || source.error_code"
                class="source-error"
              >
                <dt>Ошибка источника</dt>
                <dd>{{ source.error_detail || source.error_code }}</dd>
              </div>
            </dl>
            <SourceRecords
              v-if="(source.record_count ?? 0) > 0"
              :investigation-id="investigationId"
              :source-code="source.source_code"
              :record-count="source.record_count"
              :revision="sourceRevision(source.record_count)"
              :can-confirm-officer-type="snapshot.status === 'running'"
              :has-card="!!resolvedEntityId"
              :show-request="
                source.source_code === 'icij' ? showIciJ : undefined
              "
            />
            <details class="technical-details">
              <summary>Технические детали источника</summary>
              <p>Попыток: {{ source.attempt_count }}</p>
            </details>
          </li>
        </ul>
      </section>
    </template>
    <details class="technical-details">
      <summary>Технические детали расследования</summary>
      <p class="technical-value">{{ investigationId }}</p>
    </details>
  </section>
</template>

<style scoped>
.subject-name {
  margin-top: 0.35rem;
  color: var(--ink-soft);
  font-size: 1.1rem;
  overflow-wrap: anywhere;
}
.launch-confirmation {
  margin-top: 0.3rem;
  color: var(--muted);
}
.status-heading > div {
  min-width: 0;
}
.source-status h3 {
  font-family: inherit;
  font-size: 1.05rem;
}
.next-action {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
  margin-bottom: 1rem;
  border-color: #bccff1;
}
.next-action p {
  margin-top: 0.3rem;
}
.technical-details {
  margin-top: 0.6rem;
  color: var(--muted);
}
.technical-details summary {
  cursor: pointer;
}
.technical-details p {
  overflow-wrap: anywhere;
}
</style>
