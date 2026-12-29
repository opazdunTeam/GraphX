<script setup lang="ts">
import { computed, onScopeDispose, ref, shallowRef } from 'vue'

import {
  ApiError,
  getClaimEvidence,
  getOriginal,
  hasEvidenceLink,
  type ClaimEvidence,
} from '@/shared/api'

import LoadingState from './LoadingState.vue'

const props = defineProps<{
  claimId: string
  evidenceUrl: string
  label?: string
  initialEvidence?: ClaimEvidence
  copies?: ClaimEvidence['artifact'][]
}>()
const available = computed(() =>
  hasEvidenceLink(props.claimId, props.evidenceUrl),
)
const open = ref(!!props.initialEvidence)
const loading = ref(false)
const downloading = ref(false)
const fetched = shallowRef<ClaimEvidence>()
const evidence = computed(() => props.initialEvidence ?? fetched.value)
const loadError = ref('')
const downloadError = ref('')
const lifetime = new AbortController()
onScopeDispose(() => lifetime.abort())

const csvLocation = computed(() => {
  const locator = evidence.value?.evidence_locator
  if (
    typeof locator?.csv_file === 'string' &&
    typeof locator.csv_row === 'number'
  ) {
    return `${locator.csv_file}, строка ${locator.csv_row}`
  }
  return undefined
})

const pdfLocation = computed(() => {
  const page = evidence.value?.evidence_locator?.page_number
  if (typeof page === 'number') return `Страница ${page}`
  return undefined
})

const pdfLocationDetails = computed(() => {
  if (!pdfLocation.value) return undefined
  const locator = evidence.value?.evidence_locator ?? {}
  const entries = Object.entries<unknown>(locator).filter(
    ([key, value]) =>
      key !== 'page_number' &&
      !(key === 'fragment' && typeof value === 'string'),
  )
  return entries.length ? Object.fromEntries(entries) : undefined
})

const evidenceFragments = computed(() => {
  const values: unknown[] = [
    evidence.value?.evidence_locator?.fragment,
    evidence.value?.evidence_excerpt,
  ]
  return [
    ...new Set(
      values.filter(
        (value): value is string =>
          typeof value === 'string' &&
          !!value.trim() &&
          value !== evidence.value?.claim.raw_value,
      ),
    ),
  ]
})

const officerDetails = computed(() => {
  const record = evidence.value?.source_record
  if (record?.source_code !== 'icij' || record.record_type !== 'Officer')
    return []
  const data = record.raw_data
  return [
    { label: 'Публикация', value: data?.sourceID },
    { label: 'Страна в записи', value: data?.countries },
    { label: 'Период данных у поставщика', value: data?.valid_until },
  ].filter(({ value }) => typeof value === 'string' && value.trim())
})

const otherCopies = computed(() =>
  [
    ...new Map((props.copies ?? []).map((copy) => [copy.id, copy])).values(),
  ].filter((copy) => copy.id !== evidence.value?.artifact.id),
)

function display(value: unknown) {
  if (
    value == null ||
    (typeof value === 'string' && !/[^\p{White_Space}\p{Cc}]/u.test(value)) ||
    (typeof value === 'object' && Object.keys(value).length === 0)
  ) {
    return 'Нет данных'
  }
  return typeof value === 'string' ? value : JSON.stringify(value, null, 2)
}

async function load() {
  if (loading.value || !available.value) return
  loading.value = true
  loadError.value = ''
  try {
    fetched.value = await getClaimEvidence(
      props.claimId,
      AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
    )
  } catch (error) {
    if (lifetime.signal.aborted) return
    loadError.value =
      error instanceof ApiError && error.status === 404
        ? 'Доказательство не найдено.'
        : 'Не удалось загрузить доказательство.'
  } finally {
    loading.value = false
  }
}

function toggle() {
  open.value = !open.value
  if (open.value && !evidence.value) void load()
}

const downloadErrors: ReadonlyMap<string, string> = new Map([
  ['ARTIFACT_NOT_FOUND', 'Оригинал не найден.'],
  [
    'ARTIFACT_CORRUPTED',
    'Оригинал повреждён или не совпадает с зарегистрированным материалом.',
  ],
  [
    'ARTIFACT_TOO_LARGE',
    'Размер оригинала превышает допустимый предел загрузки.',
  ],
  ['ARTIFACT_DOWNLOAD_BUSY', 'Все загрузки заняты. Повторите попытку позже.'],
  ['ARTIFACT_UNAVAILABLE', 'Хранилище не смогло прочитать оригинал.'],
])

const originalExtensions: ReadonlyMap<string, string> = new Map([
  ['application/json', '.json'],
  ['text/csv', '.csv'],
  ['application/pdf', '.pdf'],
  ['application/zip', '.zip'],
])

async function download(artifact = evidence.value?.artifact) {
  if (!artifact || downloading.value) return
  downloading.value = true
  downloadError.value = ''
  const timeout = AbortSignal.timeout(90_000)
  try {
    const blob = await getOriginal(
      artifact,
      AbortSignal.any([lifetime.signal, timeout]),
    )
    if (lifetime.signal.aborted) return
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download =
      artifact.id + (originalExtensions.get(artifact.media_type) ?? '')
    link.click()
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  } catch (error) {
    if (lifetime.signal.aborted) return
    const reason = timeout.aborted
      ? 'Истекло время ожидания оригинала.'
      : error instanceof ApiError
        ? downloadErrors.get(error.code)
        : undefined
    downloadError.value = reason ?? 'Не удалось загрузить оригинал.'
  } finally {
    downloading.value = false
  }
}
</script>

<template>
  <div class="evidence-view">
    <button
      v-if="available && !initialEvidence"
      class="secondary-action"
      type="button"
      :aria-expanded="open"
      @click="toggle"
    >
      {{ label ?? 'Доказательство' }}
    </button>
    <p v-else-if="!available && !initialEvidence">Доказательство недоступно.</p>
    <div v-if="open" class="evidence-details">
      <LoadingState v-if="loading" label="Загружаем доказательство…" />
      <div v-if="loadError" role="alert">
        <p>{{ loadError }}</p>
        <button class="secondary-action" type="button" @click="load">
          Повторить
        </button>
      </div>
      <template v-if="evidence">
        <dl class="status-details">
          <div>
            <dt>Исходное значение</dt>
            <dd class="evidence-value">
              {{ display(evidence.claim.raw_value) }}
            </dd>
          </div>
          <div>
            <dt>Источник</dt>
            <dd v-if="evidence.source_record.source_code === 'icij'">
              <a
                href="https://offshoreleaks.icij.org/"
                target="_blank"
                rel="noopener noreferrer"
              >
                ICIJ Offshore Leaks Database
              </a>
              · International Consortium of Investigative Journalists
            </dd>
            <dd v-else>{{ evidence.source_record.source_code }}</dd>
          </div>
          <div>
            <dt>Исходная запись</dt>
            <dd>
              {{ evidence.source_record.record_type }} ·
              {{
                evidence.source_record.external_id ?? evidence.source_record.id
              }}
            </dd>
          </div>
          <div v-if="evidence.artifact.published_at">
            <dt>Дата публикации материала</dt>
            <dd>
              <time :datetime="evidence.artifact.published_at">
                {{ evidence.artifact.published_at }}
              </time>
            </dd>
          </div>
          <div v-if="evidence.artifact.retrieved_at">
            <dt>Дата получения материала GraphX</dt>
            <dd>
              <time :datetime="evidence.artifact.retrieved_at">
                {{ evidence.artifact.retrieved_at }}
              </time>
            </dd>
          </div>
          <div>
            <dt>Место в источнике</dt>
            <dd class="evidence-value">
              {{
                csvLocation ?? pdfLocation ?? display(evidence.evidence_locator)
              }}
              <template v-if="pdfLocationDetails">
                <br />{{ display(pdfLocationDetails) }}
              </template>
            </dd>
          </div>
          <div v-if="evidenceFragments.length">
            <dt>
              {{ evidenceFragments.length === 1 ? 'Фрагмент' : 'Фрагменты' }}
            </dt>
            <dd
              v-for="fragment in evidenceFragments"
              :key="fragment"
              class="evidence-value"
            >
              {{ fragment }}
            </dd>
          </div>
          <div v-for="{ label: title, value } in officerDetails" :key="title">
            <dt>{{ title }}</dt>
            <dd>{{ value }}</dd>
          </div>
        </dl>
        <button
          class="secondary-action"
          type="button"
          :disabled="downloading"
          @click="download()"
        >
          {{ downloading ? 'Загружаем оригинал…' : 'Скачать оригинал' }}
        </button>
        <div v-if="downloadError && otherCopies.length">
          <p>Можно скачать другую копию файла.</p>
          <ul>
            <li v-for="copy in otherCopies" :key="copy.id">
              <button
                class="secondary-action"
                type="button"
                :disabled="downloading"
                @click="download(copy)"
              >
                Скачать копию {{ copy.id.slice(0, 8) }}
              </button>
            </li>
          </ul>
        </div>
        <details v-if="evidence.source_record.raw_data">
          <summary>Исходные поля</summary>
          <p class="evidence-value">
            {{ display(evidence.source_record.raw_data) }}
          </p>
        </details>
        <p v-if="downloadError" role="alert">{{ downloadError }}</p>
      </template>
    </div>
  </div>
</template>

<style scoped>
.evidence-details {
  margin-block: 0.6rem;
  padding-inline-start: 0.8rem;
  border-inline-start: 2px solid currentColor;
  overflow-wrap: anywhere;
}

.evidence-view {
  margin-block-start: 0.4rem;
}

.evidence-view button:disabled {
  opacity: 0.62;
  cursor: default;
}

.evidence-value {
  white-space: pre-wrap;
}
.evidence-details details {
  margin-top: 0.6rem;
}
.evidence-details summary {
  color: var(--blue-dark);
  cursor: pointer;
}
</style>
