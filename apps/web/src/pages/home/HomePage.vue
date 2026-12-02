<script setup lang="ts">
import { RouterLink, useRouter } from 'vue-router'

import { EmptyState, ErrorState, LoadingState } from '@/shared/ui'

import { useInvestigationForm } from './useInvestigationForm'

const router = useRouter()
const {
  type,
  name,
  identifierType,
  identifier,
  selectedCodes,
  sources,
  catalogLoading,
  catalogError,
  submitting,
  formError,
  submitError,
  accepted,
  loadSources,
  submit,
} = useInvestigationForm()

async function startInvestigation() {
  const result = await submit()
  if (result) {
    await router.push({
      name: 'investigation-status',
      params: { id: result.id },
      state: { acceptedInvestigationId: result.id },
    })
  }
}
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <header class="page-heading">
      <h1 id="page-title">Новое расследование</h1>
      <p>Укажите, кого проверить, и выберите источники для поиска.</p>
    </header>
    <form class="investigation-form" @submit.prevent="startInvestigation">
      <section class="panel subject-panel" aria-labelledby="subject-title">
        <h2 id="subject-title">Субъект поиска</h2>
        <fieldset
          :disabled="submitting || !!accepted"
          aria-labelledby="subject-title"
        >
          <div class="subject-fields">
            <label>
              Тип субъекта
              <select v-model="type" @change="selectedCodes = []">
                <option value="person">Человек</option>
                <option value="organization">Организация</option>
              </select>
            </label>
            <label>
              {{
                type === 'organization'
                  ? 'Название организации'
                  : 'Имя человека'
              }}
              <input v-model="name" name="subject-name" />
            </label>
          </div>
          <details class="identifier-group">
            <summary>
              {{
                identifierType || identifier
                  ? 'Идентификатор указан'
                  : 'Поиск по идентификатору'
              }}
            </summary>
            <p id="identifier-hint">
              Можно указать идентификатор вместо имени или названия.
            </p>
            <div class="identifier-fields">
              <label>
                Тип идентификатора
                <input
                  v-model="identifierType"
                  name="identifier-type"
                  aria-describedby="identifier-hint"
                />
              </label>
              <label>
                Значение идентификатора
                <input
                  v-model="identifier"
                  name="identifier-value"
                  aria-describedby="identifier-hint"
                />
              </label>
            </div>
          </details>
        </fieldset>
      </section>
      <section class="panel source-panel" aria-labelledby="sources-title">
        <h2 id="sources-title">Источники</h2>
        <fieldset
          :disabled="submitting || !!accepted"
          aria-labelledby="sources-title"
        >
          <LoadingState v-if="catalogLoading" label="Загружаем источники…" />
          <ErrorState
            v-else-if="catalogError"
            title="Не удалось загрузить источники"
            description="Повторите загрузку списка, чтобы выбрать источники для расследования."
            :request-id="catalogError.requestId"
            retryable
            @retry="loadSources"
          />
          <EmptyState
            v-else-if="!sources.length"
            title="Нет доступных источников"
            description="Для этого типа субъекта сейчас нет включённых источников поиска."
          >
            <template #actions>
              <button type="button" @click="loadSources">
                Обновить список
              </button>
            </template>
          </EmptyState>
          <div v-else class="source-options">
            <label
              v-for="source in sources"
              :key="source.code"
              class="source-option"
            >
              <span>{{ source.name }}</span>
              <input
                v-model="selectedCodes"
                type="checkbox"
                :value="source.code"
              />
            </label>
          </div>
        </fieldset>
      </section>
      <div class="form-actions">
        <p v-if="formError" class="validation-error" role="alert">
          {{ formError }}
        </p>
        <ErrorState
          v-if="submitError"
          :title="submitError.title"
          :description="submitError.description"
          :request-id="submitError.requestId"
          :retryable="submitError.refreshSources"
          retry-label="Обновить источники"
          @retry="loadSources"
        />
        <div class="form-actions-row">
          <button
            v-if="!accepted"
            class="primary-action"
            type="submit"
            :disabled="
              catalogLoading || !!catalogError || !sources.length || submitting
            "
          >
            {{ submitting ? 'Отправляем…' : 'Запустить расследование' }}
          </button>
          <RouterLink
            v-else
            class="primary-action"
            :to="{
              name: 'investigation-status',
              params: { id: accepted.id },
              state: { acceptedInvestigationId: accepted.id },
            }"
          >
            Открыть статус расследования
          </RouterLink>
          <span
            v-if="sources.length && !accepted"
            class="source-selection"
            aria-live="polite"
          >
            Выбрано {{ selectedCodes.length }} из {{ sources.length }}
          </span>
        </div>
      </div>
    </form>
  </section>
</template>
