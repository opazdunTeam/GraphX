<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'

import { InvestigationHeading, InvestigationNavigation } from '@/shared/ui'

import ReviewListSection from './ReviewListSection.vue'

const route = useRoute()
const id = computed(() => String(route.params.id))
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <InvestigationHeading>
      <h1 id="page-title">Проверки совпадений</h1>
    </InvestigationHeading>
    <InvestigationNavigation :id="id" active="reviews" />
    <ReviewListSection :investigation-id="id" status="open" />
    <ReviewListSection :investigation-id="id" status="decided" />
  </section>
</template>
