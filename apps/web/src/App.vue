<script setup lang="ts">
import { nextTick, watch } from 'vue'
import { RouterView, useRoute } from 'vue-router'

import { AppLayout } from '@/shared/ui'

const route = useRoute()
watch(
  () => route.path,
  async () => {
    await nextTick()
    const heading = document.getElementById('page-title')
    if (heading) {
      heading.tabIndex = -1
      heading.focus()
    }
  },
)
</script>

<template>
  <AppLayout>
    <RouterView />
  </AppLayout>
</template>
