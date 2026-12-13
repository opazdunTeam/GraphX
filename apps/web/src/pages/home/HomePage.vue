<script setup lang="ts">
import { computed, nextTick, onScopeDispose, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'

import { EmptyState, ErrorState, LoadingState } from '@/shared/ui'

import { useInvestigationForm } from './useInvestigationForm'

const router = useRouter()
const {
  type,
  name,
  identifierType,
  identifier,
  sourceMode,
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

const menuCloseDelay = 350
const subjectTypeSelect = ref<HTMLSelectElement>()
const subjectTypeKey = ref(0)
let subjectTypeTimer: number | undefined
const showSourceList = ref(false)
const sourceListPanel = ref<HTMLElement>()
let sourceListTimer: number | undefined
const demonstration = computed(() =>
  sources.value.find(({ code }) => code === 'fixture'),
)
const realSources = computed(() =>
  sources.value.filter(({ code }) => code !== 'fixture'),
)

function cancelSubjectTypeClose() {
  window.clearTimeout(subjectTypeTimer)
}

function scheduleSubjectTypeClose(event: PointerEvent) {
  const select = subjectTypeSelect.value
  if (
    event.pointerType !== 'mouse' ||
    !select ||
    getComputedStyle(select).appearance !== 'base-select' ||
    !select.matches(':open')
  )
    return
  cancelSubjectTypeClose()
  subjectTypeTimer = window.setTimeout(async () => {
    if (!select.matches(':open')) return
    const restoreFocus = select.contains(document.activeElement)
    // The native picker has no close method. Replacing the control closes it
    // while v-model preserves the selected type.
    subjectTypeKey.value++
    await nextTick()
    if (restoreFocus) subjectTypeSelect.value?.focus({ preventScroll: true })
  }, menuCloseDelay)
}

function cancelSourceListClose() {
  window.clearTimeout(sourceListTimer)
}

function closeSourceList() {
  cancelSourceListClose()
  showSourceList.value = false
}

function scheduleSourceListClose(event: PointerEvent) {
  if (!showSourceList.value || event.pointerType === 'touch') return
  cancelSourceListClose()
  sourceListTimer = window.setTimeout(closeSourceList, menuCloseDelay)
}

function toggleSourceList() {
  if (showSourceList.value) closeSourceList()
  else showSourceList.value = true
}

function onSourceListBlur(event: FocusEvent) {
  if (event.relatedTarget || !sourceListPanel.value?.matches(':hover')) {
    closeSourceList()
  }
}

onScopeDispose(() => {
  cancelSubjectTypeClose()
  cancelSourceListClose()
})

function resetSourceMode() {
  closeSourceList()
  sourceMode.value = undefined
}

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
        <h2 id="subject-title">Кого ищем?</h2>
        <fieldset
          :disabled="submitting || !!accepted"
          aria-labelledby="subject-title"
        >
          <div class="subject-fields">
            <label>
              Тип объекта
              <span
                class="subject-type"
                @pointerenter="cancelSubjectTypeClose"
                @pointerleave="scheduleSubjectTypeClose"
              >
                <select
                  :key="subjectTypeKey"
                  ref="subjectTypeSelect"
                  v-model="type"
                  @change="resetSourceMode"
                >
                  <option value="person">Человек</option>
                  <option value="organization">Организация</option>
                </select>
              </span>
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
            <label v-if="demonstration" class="source-option">
              <span>Тестовые данные</span>
              <input
                v-model="sourceMode"
                value="fixture"
                name="source-mode"
                type="radio"
              />
            </label>
            <div
              v-if="realSources.length"
              class="real-source-option"
              @keydown.esc="closeSourceList"
            >
              <label class="source-option">
                <span>Реальные источники</span>
                <input
                  v-model="sourceMode"
                  name="source-mode"
                  type="radio"
                  value="real"
                />
              </label>
              <button
                type="button"
                class="source-list-button"
                aria-label="Список реальных источников"
                aria-controls="real-source-list"
                :aria-expanded="showSourceList"
                @click="toggleSourceList"
                @blur="onSourceListBlur"
                @pointerenter="cancelSourceListClose"
                @pointerleave="scheduleSourceListClose"
              >
                {{ realSources.length }}
              </button>
              <div
                v-show="showSourceList"
                ref="sourceListPanel"
                class="source-list-popup"
                @pointerenter="cancelSourceListClose"
                @pointerleave="scheduleSourceListClose"
              >
                <ul id="real-source-list">
                  <li
                    v-for="source in realSources"
                    :key="source.code"
                    :data-source="source.code"
                  >
                    {{ source.name }}
                  </li>
                </ul>
              </div>
            </div>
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
            v-if="selectedCodes.length && !accepted"
            class="source-selection"
            aria-live="polite"
          >
            Выбрано источников: {{ selectedCodes.length }}
          </span>
        </div>
      </div>
    </form>
  </section>
</template>

<style scoped>
.subject-type,
.real-source-option {
  position: relative;
}

.subject-type::after {
  position: absolute;
  inset-block-start: 50%;
  inset-inline-end: 0.85rem;
  width: 0.52rem;
  height: 0.52rem;
  transform: translateY(-70%) rotate(45deg);
  border: solid var(--ink-soft);
  border-width: 0 2px 2px 0;
  content: '';
  pointer-events: none;
}

.subject-type select {
  appearance: none;
  padding-inline: 0.85rem 2rem;
  cursor: pointer;
}

@supports (appearance: base-select) {
  .subject-type select,
  .subject-type select::picker(select) {
    appearance: base-select;
  }

  .subject-type select::picker-icon {
    display: none;
  }

  .subject-type select::picker(select) {
    position-area: block-end span-inline-end;
    position-try-fallbacks: none;
    justify-self: start;
    inline-size: anchor-size(inline);
    max-block-size: 100%;
    margin-block-start: 0.3rem;
    padding: 0.25rem 0;
    border: 1px solid var(--line);
    border-radius: var(--radius-sm);
    background: var(--white);
    box-shadow: 0 8px 18px rgb(15 23 42 / 12%);
    overflow-y: auto;
  }

  .subject-type option {
    display: flex;
    gap: 0.65rem;
    justify-content: space-between;
    padding: 0.65rem 0.85rem;
    color: var(--ink);
    cursor: pointer;
  }

  .subject-type option:is(:checked, :hover, :focus-visible) {
    background: var(--blue-soft);
  }

  .subject-type option::checkmark {
    order: 1;
    color: var(--blue-dark);
  }
}

.real-source-option .source-option span {
  margin-inline-end: 1.8rem;
}

.source-list-button {
  position: absolute;
  inset-block-start: 50%;
  inset-inline-end: 2.45rem;
  min-width: 1.65rem;
  min-height: 1.65rem;
  padding: 0.1rem 0.3rem;
  transform: translateY(-50%);
  border: 1px solid var(--line);
  border-radius: var(--radius-sm);
  color: var(--blue-dark);
  background: var(--white);
  cursor: pointer;
}

.source-list-button:is(:hover, :focus-visible, [aria-expanded='true']) {
  border-color: var(--blue);
  color: var(--blue-dark);
  background: var(--blue-soft);
}

.source-list-popup {
  position: absolute;
  z-index: 1;
  inset-block-start: 100%;
  inset-inline: 0;
  padding-block-start: 0.3rem;
}

.source-list-popup ul {
  display: grid;
  gap: 0.45rem;
  margin: 0;
  padding: 0.7rem 0.9rem;
  border: 1px solid var(--line);
  border-radius: var(--radius-sm);
  color: var(--ink);
  background: var(--white);
  box-shadow: 0 8px 18px rgb(15 23 42 / 12%);
  font-size: 0.875rem;
  list-style: none;
}
</style>
