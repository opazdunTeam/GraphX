<script setup lang="ts">
import { RouterLink } from 'vue-router'

import brandMark from '@/assets/graphx-mark.svg'
</script>

<template>
  <div class="app-layout">
    <header class="app-header">
      <div class="app-header-inner">
        <RouterLink class="app-brand" to="/" aria-label="GraphX, на главную">
          <img :src="brandMark" alt="" width="40" height="40" />
          <span>GraphX</span>
        </RouterLink>
        <nav
          v-if="$slots.navigation"
          class="app-navigation"
          aria-label="Основная навигация"
        >
          <slot name="navigation" />
        </nav>
      </div>
    </header>
    <main class="app-content">
      <slot />
    </main>
  </div>
</template>
