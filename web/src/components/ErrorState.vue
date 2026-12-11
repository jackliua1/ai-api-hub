<script setup lang="ts">
defineProps<{ message: string }>()
defineEmits<{ retry: [] }>()
</script>
<template><div role="alert" class="error-state"><span>{{ message }}</span><el-button size="small" @click="$emit('retry')">重新加载</el-button></div></template>
