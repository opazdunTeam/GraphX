<script setup lang="ts">
import { computed, nextTick, ref, useId, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'

import { isUuid, type InvestigationSourceRecordPage } from '@/shared/api'
import { EmptyState, ErrorState, EvidenceView, LoadingState } from '@/shared/ui'

import { useSourceRecords } from './useSourceRecords'
import OfficerTypeForm from './OfficerTypeForm.vue'

const props = defineProps<{
  investigationId: string
  sourceCode: string
  recordCount?: number
  revision: string
  investigationRunning: boolean
  hasCard: boolean
  showRequest?: { id: string }
}>()
const route = useRoute()
const returnRecord = computed(() =>
  route.query.source === props.sourceCode && isUuid(route.query.record)
    ? route.query.record.toLowerCase()
    : undefined,
)
const resultsId = useId()
const records = ref<HTMLUListElement>()
const disclosure = ref<HTMLButtonElement>()
const resultsBody = ref<HTMLElement>()
const targetRecord = ref<string>()
const { expanded, page, loading, error, hasUpdates, load } = useSourceRecords(
  () => props.investigationId,
  () => props.sourceCode,
  () => props.revision,
  () => targetRecord.value,
)
const editing = ref<string>()
const reveal = ref<'pending' | 'return'>()
const recordUnavailable = ref(false)
type SubmitFocus = { submitter: HTMLElement | null; origin: Element | null }
const savedFocus = ref<SubmitFocus & { id: string }>()

function refreshAfterConfirmation(id: string, focus: SubmitFocus) {
  if (focus.submitter || focus.origin?.closest('.officer-type-form')) {
    savedFocus.value = { id, ...focus }
  }
  void load()
}

watch([page, loading, error], async ([result, busy, failure]) => {
  const saved = savedFocus.value
  if (!saved || busy || !result) return
  const index = result.items.findIndex((record) => record.id === saved.id)
  const record = result.items[index]
  if (!failure && record && canConfirm(record)) return
  savedFocus.value = undefined
  await nextTick()
  if (
    document.activeElement !== document.body &&
    document.activeElement !== saved.submitter &&
    document.activeElement !== saved.origin
  )
    return
  const row = records.value?.children.item(index)
  const next = failure
    ? resultsBody.value?.querySelector<HTMLButtonElement>('.error-state button')
    : (row?.querySelector<HTMLAnchorElement>('.record-actions a') ??
      row?.querySelector('h4'))
  const focus = next ?? disclosure.value
  focus?.focus()
})

function revealRecord(id: string, action: 'pending' | 'return') {
  targetRecord.value = id.toLowerCase()
  reveal.value = action
  recordUnavailable.value = false
  if (
    expanded.value &&
    !page.value?.items.some((record) => record.id === targetRecord.value)
  ) {
    void load()
  }
  expanded.value = true
}

watch(
  () => props.showRequest,
  (request) => {
    if (request) revealRecord(request.id, 'pending')
  },
  { immediate: true },
)

watch(
  returnRecord,
  (record) => {
    if (record) revealRecord(record, 'return')
  },
  { immediate: true },
)

watch(
  [page, reveal, expanded, loading],
  async ([result, requested, visible, busy]) => {
    if (!requested || !visible || !result || busy || error.value) return
    reveal.value = undefined
    const recordId = targetRecord.value
    const index = result.items.findIndex((record) => record.id === recordId)
    const found = result.items[index]
    recordUnavailable.value = !found
    if (requested === 'pending' && found && canConfirm(found))
      editing.value = recordId
    await nextTick()
    const target =
      records.value?.children.item(index)?.querySelector('h4') ??
      disclosure.value
    target?.focus()
  },
)

async function setEditing(recordId: string | undefined) {
  editing.value = recordId
  await nextTick()
  const index =
    page.value?.items.findIndex((record) => record.id === recordId) ?? -1
  records.value?.children.item(index)?.querySelector('h4')?.focus()
}

async function deferEditing(recordId: string) {
  editing.value = undefined
  await nextTick()
  const index =
    page.value?.items.findIndex((record) => record.id === recordId) ?? -1
  records.value?.children
    .item(index)
    ?.querySelector<HTMLButtonElement>('.record-actions button')
    ?.focus()
}

async function loadFromControl(append = false, recordId?: string) {
  if (loading.value) return
  const control = document.activeElement
  const firstNewIndex = page.value?.items.length ?? 0
  await load(append)
  await nextTick()
  if (control?.tagName !== 'BUTTON') return
  if (
    document.activeElement === control ||
    (document.activeElement === document.body && !control.isConnected)
  ) {
    const index = recordId
      ? (page.value?.items.findIndex((record) => record.id === recordId) ?? -1)
      : append
        ? firstNewIndex
        : 0
    const target = error.value
      ? resultsBody.value?.querySelector<HTMLButtonElement>(
          '.error-state button',
        )
      : records.value?.children.item(index)?.querySelector('h4')
    if (target) target.focus()
    else if (!control.isConnected) disclosure.value?.focus()
  }
}

const recordForms: Record<string, string> = {
  one: 'запись',
  few: 'записи',
  many: 'записей',
}
const pluralRules = new Intl.PluralRules('ru-RU')
const purposeLabels = {
  subject_discovery: 'Первичный поиск',
  enrichment: 'Дополнительные данные',
  branch_expansion: 'Поиск по связям',
}
const recordTypeLabels: ReadonlyMap<string, string> = new Map([
  ['Officer', 'Запись ICIJ'],
  ['person', 'Запись о человеке'],
  ['organization', 'Запись об организации'],
])

type SourceRecord = InvestigationSourceRecordPage['items'][number]

function isOfficer(record: SourceRecord) {
  return record.source_code === 'icij' && record.record_type === 'Officer'
}

function canConfirm(record: SourceRecord) {
  return (
    isOfficer(record) &&
    record.purpose === 'subject_discovery' &&
    record.source_active !== false &&
    props.investigationRunning &&
    !record.confirmed_officer_type &&
    !record.review_id &&
    !record.entity_id
  )
}

function matchingNote(record: SourceRecord) {
  if (record.source_active === false) return 'Архивная запись источника.'
  if (isOfficer(record)) {
    if (record.confirmed_officer_type === 'organization')
      return 'Подтверждена организация. Запись исключена из поиска по человеку.'
    if (!canConfirm(record)) return 'Тип записи не подтверждён.'
    if (props.hasCard)
      return 'Тип можно уточнить, если хотите проверить эту запись.'
    return 'Уточните тип записи перед проверкой совпадения.'
  }
  return record.record_type === 'person' ||
    record.record_type === 'organization'
    ? 'Для записи нет проверки совпадения.'
    : 'Сопоставление этого типа записей пока недоступно.'
}
function recordTitle(record: InvestigationSourceRecordPage['items'][number]) {
  return record.display_name ?? record.external_id_preview ?? 'Запись без имени'
}
function found(count: number) {
  return `Найдено ${count} ${recordForms[pluralRules.select(count)]}`
}
function recordQuery(recordId: string) {
  return {
    ...route.query,
    source: props.sourceCode,
    record: recordId,
  }
}
</script>

<template>
  <div class="source-results">
    <div class="source-results-heading">
      <p v-if="recordCount" class="record-count">
        <strong>{{ found(recordCount) }}</strong>
      </p>
      <button
        ref="disclosure"
        class="secondary-action"
        type="button"
        :aria-expanded="expanded"
        :aria-controls="resultsId"
        @click="expanded = !expanded"
      >
        {{ expanded ? 'Свернуть записи' : 'Показать записи' }}
      </button>
    </div>
    <div
      v-if="expanded"
      :id="resultsId"
      ref="resultsBody"
      class="source-results-body"
    >
      <p v-if="sourceCode === 'icij' && !hasCard && (recordCount ?? 0) > 1">
        Если подходит одна запись, начните с неё. Остальные можно оставить без
        решения.
      </p>
      <p v-if="recordUnavailable" role="status">
        Эта запись больше недоступна в списке.
      </p>
      <button
        v-if="hasUpdates && !error"
        class="secondary-action records-update"
        type="button"
        :aria-disabled="loading"
        @click="loadFromControl()"
      >
        Обновить список
      </button>
      <ul v-if="page?.items.length" ref="records" class="record-list">
        <li v-for="record in page.items" :key="record.id" class="record-row">
          <div class="record-description">
            <h4 tabindex="-1">{{ recordTitle(record) }}</h4>
            <p>
              <span>{{ purposeLabels[record.purpose] }} · </span>
              <span>{{
                recordTypeLabels.get(record.record_type) ?? record.record_type
              }}</span>
              <code v-if="record.external_id_preview && record.display_name">
                {{ ' · ' + record.external_id_preview }}
              </code>
            </p>
            <p v-if="!record.review_id && !record.entity_id" class="match-note">
              {{ matchingNote(record) }}
            </p>
          </div>
          <div class="record-actions">
            <RouterLink
              v-if="record.entity_id"
              class="secondary-action"
              :to="{
                name: 'entity-detail',
                params: { id: investigationId, entityId: record.entity_id },
                query: recordQuery(record.id),
              }"
            >
              Открыть карточку
            </RouterLink>
            <RouterLink
              v-else-if="record.review_id"
              class="secondary-action outlined-action"
              :to="{
                name: 'review-detail',
                params: { reviewId: record.review_id },
                query: recordQuery(record.id),
              }"
            >
              {{
                investigationRunning && record.source_active !== false
                  ? 'Проверить совпадение'
                  : 'Открыть проверку'
              }}
            </RouterLink>
            <button
              v-else-if="canConfirm(record) && editing !== record.id"
              class="secondary-action outlined-action"
              type="button"
              @click="setEditing(record.id)"
            >
              Уточнить тип записи
            </button>
          </div>
          <EvidenceView
            v-if="record.evidence_claim_id"
            class="record-evidence"
            :claim-id="record.evidence_claim_id"
            :evidence-url="`/api/v1/claims/${record.evidence_claim_id}/evidence`"
            label="Посмотреть запись источника"
          />
          <p v-else class="record-evidence match-note">
            Доказательство недоступно.
          </p>
          <OfficerTypeForm
            v-if="canConfirm(record) && editing === record.id"
            class="record-evidence"
            :investigation-id="investigationId"
            :record-id="record.id"
            :claim-id="record.evidence_claim_id ?? undefined"
            @defer="deferEditing(record.id)"
            @confirmed="refreshAfterConfirmation(record.id, $event)"
          />
        </li>
      </ul>
      <LoadingState v-if="loading" label="Загружаем записи источника…" />
      <ErrorState
        v-if="error"
        :description="
          error.append
            ? 'Не удалось загрузить следующую страницу.'
            : 'Не удалось загрузить записи источника.'
        "
        :request-id="error.requestId"
        retryable
        @retry="loadFromControl(error.append)"
      />
      <EmptyState
        v-else-if="page?.items.length === 0"
        title="Записей пока нет"
      />
      <button
        v-if="page?.next_cursor"
        class="secondary-action"
        type="button"
        :aria-disabled="loading"
        @click="loadFromControl(true)"
      >
        Показать ещё записи
      </button>
    </div>
  </div>
</template>

<style scoped>
.source-results {
  margin-top: 1rem;
  padding-top: 1rem;
  border-top: 1px solid var(--line);
}
.source-results-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 0.6rem 1rem;
}
.record-count {
  display: inline-flex;
  padding: 0.35rem 0.75rem;
  border-radius: 999px;
  background: var(--blue-soft);
  color: var(--blue-dark);
  font-size: 0.9rem;
}
.source-results-body {
  margin-top: 0.75rem;
}
.records-update {
  margin-bottom: 0.75rem;
}
.record-list {
  display: grid;
  gap: 0.65rem;
  padding: 0;
  margin: 0 0 0.75rem;
  list-style: none;
}
.record-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 0.3rem 0.85rem;
  padding: 0.9rem;
  border: 1px solid var(--line);
  border-radius: var(--radius-sm);
  background: var(--surface);
}
.record-description {
  overflow-wrap: anywhere;
}
.record-description h4 {
  margin: 0 0 0.25rem;
  color: var(--ink);
}
.record-description p,
.match-note {
  color: var(--muted);
  font-size: 0.875rem;
}
.record-description code {
  font-family: var(--mono);
}
.record-evidence {
  grid-column: 1 / -1;
}
@media (max-width: 640px) {
  .record-row {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
