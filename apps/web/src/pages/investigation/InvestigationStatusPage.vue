<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import type { InvestigationStatusSnapshot } from '@/shared/api'
import { EmptyState, ErrorState, LoadingState } from '@/shared/ui'

import { useInvestigationStatus } from './useInvestigationStatus'

const route = useRoute()
const { options } = useRouter()
const investigationId = computed(() => String(route.params.id))
const { snapshot, error, loading, refresh } =
  useInvestigationStatus(investigationId)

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
  succeeded: 'Результат получен',
  not_found: 'Ничего не найдено',
  completed_partial: 'Часть результатов получена',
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
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <header class="page-heading status-heading">
      <h1 id="page-title">Статус расследования</h1>
      <RouterLink class="secondary-action" to="/">
        <span>Новое расследование</span>
      </RouterLink>
    </header>
    <dl class="investigation-meta">
      <div>
        <dt>Идентификатор расследования</dt>
        <dd class="technical-value">{{ investigationId }}</dd>
      </div>
      <div
        v-if="options.history.state.acceptedInvestigationId === investigationId"
      >
        <dt>Подтверждение запуска</dt>
        <dd>
          <span class="status-badge" data-status="running">
            {{ 'Принято в работу' }}
          </span>
        </dd>
      </div>
    </dl>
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
      <div class="state-actions">
        <RouterLink
          class="secondary-action"
          :to="{
            name: 'investigation-reviews',
            params: { id: investigationId },
          }"
        >
          Проверки совпадений ({{ snapshot.pending_review_count }} открыто)
        </RouterLink>
      </div>
      <div class="status-overview">
        <section class="panel progress-panel" aria-labelledby="progress-title">
          <div class="panel-heading">
            <h2 id="progress-title">Ход расследования</h2>
            <span class="status-badge" :data-status="snapshot.status">{{
              investigationLabels[snapshot.status]
            }}</span>
          </div>
          <dl class="status-details">
            <div>
              <dt>Этап</dt>
              <dd>{{ stageLabels[snapshot.stage] }}</dd>
            </div>
            <div>
              <dt>Завершено заданий</dt>
              <dd>
                {{ snapshot.progress.terminal_jobs }} из
                {{ snapshot.progress.known_jobs }} известных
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
          <h2 id="result-summary-title">Полученные результаты</h2>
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
          >
            <h3>{{ source.source_code }}</h3>
            <dl class="status-details source-details">
              <div>
                <dt class="visually-hidden">Состояние</dt>
                <dd>
                  <span class="status-badge" :data-status="source.status">{{
                    sourceLabels[source.status]
                  }}</span>
                </dd>
              </div>
              <div>
                <dt>Попытки</dt>
                <dd>{{ source.attempt_count }}</dd>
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
                <dt>Последняя проблема</dt>
                <dd>{{ source.error_detail || source.error_code }}</dd>
              </div>
            </dl>
          </li>
        </ul>
      </section>
    </template>
  </section>
</template>
