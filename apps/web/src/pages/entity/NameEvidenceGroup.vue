<script setup lang="ts">
import { computed, onScopeDispose, ref, shallowRef } from 'vue'

import {
  getClaimEvidence,
  hasEvidenceLink,
  type ClaimEvidence,
} from '@/shared/api'
import { EvidenceView, LoadingState } from '@/shared/ui'

type Reference = { claimId: string; url: string }
const props = defineProps<{ references: Reference[] }>()
const batchSize = 6
const open = ref(false)
const loading = ref(false)
const until = ref(0)
const visibleCount = ref(0)
const loaded = shallowRef(new Map<string, ClaimEvidence>())
const failed = shallowRef(new Set<string>())
const lifetime = new AbortController()
onScopeDispose(() => lifetime.abort())

const groups = computed(() => {
  const materials = new Map<string, ClaimEvidence[]>()
  for (const reference of props.references) {
    const item = loaded.value.get(reference.claimId)
    if (!item) continue
    const record = item.source_record
    const artifact = item.artifact
    const key = /^[a-f0-9]{64}$/i.test(artifact.sha256)
      ? JSON.stringify([
          record.source_code,
          record.record_type,
          record.external_id,
          artifact.sha256.toLowerCase(),
          artifact.media_type,
          artifact.byte_size,
          artifact.source_uri,
          artifact.published_at,
          item.evidence_locator,
          item.claim.predicate,
          item.claim.raw_value,
          item.claim.temporal,
          item.evidence_excerpt,
          record.raw_data,
        ])
      : item.claim.id
    const group = materials.get(key)
    if (group) group.push(item)
    else materials.set(key, [item])
  }
  return [...materials.values()]
})

async function loadBatch(signal: AbortSignal, retry: boolean) {
  const batch = retry
    ? props.references
        .filter((item) => failed.value.has(item.claimId))
        .slice(0, batchSize)
    : props.references.slice(until.value, until.value + batchSize)
  if (!batch.length) return
  if (!retry) until.value += batch.length
  const results = await Promise.allSettled(
    batch.map(({ claimId, url }) => {
      if (!hasEvidenceLink(claimId, url))
        return Promise.reject(new Error('Invalid evidence URL'))
      return getClaimEvidence(claimId, signal)
    }),
  )
  if (lifetime.signal.aborted) return
  const next = new Map(loaded.value)
  const errors = new Set(failed.value)
  for (const [index, result] of results.entries()) {
    const { claimId } = batch[index]!
    if (result.status === 'fulfilled') {
      next.set(claimId, result.value)
      errors.delete(claimId)
    } else {
      errors.add(claimId)
    }
  }
  loaded.value = next
  failed.value = errors
}

async function load(retry = false) {
  if (loading.value || lifetime.signal.aborted) return
  loading.value = true
  try {
    const signal = AbortSignal.any([
      lifetime.signal,
      AbortSignal.timeout(15_000),
    ])
    if (!until.value || retry) await loadBatch(signal, retry)
    if (lifetime.signal.aborted) return
    visibleCount.value = groups.value.length
    while (
      visibleCount.value === groups.value.length &&
      until.value < props.references.length &&
      !signal.aborted
    ) {
      await loadBatch(signal, false)
    }
  } finally {
    if (!lifetime.signal.aborted) loading.value = false
  }
}

function toggle() {
  open.value = !open.value
  if (open.value && until.value === 0) void load()
}
</script>

<template>
  <div class="evidence-group">
    <button
      class="secondary-action"
      type="button"
      :aria-expanded="open"
      @click="toggle"
    >
      Доказательства
    </button>
    <div v-if="open">
      <template
        v-for="group in groups.slice(0, visibleCount)"
        :key="group[0]?.claim.id"
      >
        <EvidenceView
          v-if="group[0]"
          :claim-id="group[0].claim.id"
          :evidence-url="`/api/v1/claims/${group[0].claim.id}/evidence`"
          :initial-evidence="group[0]"
          :copies="group.slice(1).map((item) => item.artifact)"
        />
      </template>
      <LoadingState v-if="loading" label="Загружаем доказательства…" />
      <div v-if="failed.size" role="status">
        <p>Не удалось загрузить часть доказательств.</p>
        <button
          class="secondary-action"
          type="button"
          :disabled="loading"
          @click="load(true)"
        >
          Повторить
        </button>
      </div>
      <button
        v-if="visibleCount < groups.length"
        class="secondary-action"
        type="button"
        :disabled="loading"
        @click="load()"
      >
        Ещё доказательства
      </button>
      <button
        v-else-if="!loading && until < references.length"
        class="secondary-action"
        type="button"
        @click="load()"
      >
        Продолжить проверку материалов
      </button>
    </div>
  </div>
</template>

<style scoped>
.evidence-group {
  margin-top: 0.4rem;
}
</style>
