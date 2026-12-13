<script setup lang="ts">
import { RouterLink } from 'vue-router'
</script>

<template>
  <header class="page-heading status-heading">
    <div><slot /></div>
    <slot name="action">
      <RouterLink class="secondary-action" to="/">
        Новое расследование
      </RouterLink>
    </slot>
  </header>
</template>
