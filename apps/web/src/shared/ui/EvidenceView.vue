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

const props = defineProps<{ claimId: string; evidenceUrl: string }>()
const available = computed(() =>
  hasEvidenceLink(props.claimId, props.evidenceUrl),
)
const open = ref(false)
const loading = ref(false)
const downloading = ref(false)
const evidence = shallowRef<ClaimEvidence>()
const loadError = ref('')
const downloadError = ref('')
const lifetime = new AbortController()
onScopeDispose(() => lifetime.abort())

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
    evidence.value = await getClaimEvidence(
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

async function download() {
  if (!evidence.value || downloading.value) return
  downloading.value = true
  downloadError.value = ''
  const artifact = evidence.value.artifact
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
      v-if="available"
      class="secondary-action"
      type="button"
      :aria-expanded="open"
      @click="toggle"
    >
      Доказательство
    </button>
    <p v-else>Доказательство недоступно.</p>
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
          <div>
            <dt>Место в документе</dt>
            <dd class="evidence-value">
              {{ display(evidence.evidence_locator) }}
            </dd>
          </div>
          <div v-if="evidence.source_record.raw_data">
            <dt>Поля строки CSV</dt>
            <dd class="evidence-value">
              {{ display(evidence.source_record.raw_data) }}
            </dd>
          </div>
          <div v-if="evidence.evidence_excerpt">
            <dt>Фрагмент</dt>
            <dd class="evidence-value">{{ evidence.evidence_excerpt }}</dd>
          </div>
        </dl>
        <button
          class="secondary-action"
          type="button"
          :disabled="downloading"
          @click="download"
        >
          {{ downloading ? 'Загружаем оригинал…' : 'Открыть оригинал' }}
        </button>
        <slot v-if="evidence.source_record.raw_data" />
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
</style>
