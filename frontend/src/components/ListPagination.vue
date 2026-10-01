<script setup lang="ts">
/**
 * 列表分页条（统一规格，25 §三；口径 2026-10-01 业务方确认）。
 *
 * 为什么要有这个组件：此前 18 处 `el-pagination` 各写各的（多为
 * `layout="total, prev, pager, next"`，没有每页条数切换、没有跳页），
 * 且页大小缺省行为不一致。把规格收在一个组件里，页面只传状态与事件。
 *
 * 规格：`total, sizes, prev, pager, next, jumper`；每页可选 10/20/50/100（与后端上限一致）。
 * 状态由 `usePagination` 提供（默认 20、记忆、越界钳制），本组件是**纯展示 + 事件**，
 * 不自己持有状态——避免"两处分页状态"这类难查的问题。
 */
import { PAGE_SIZE_OPTIONS } from '@/composables/usePagination'

const props = withDefaults(
  defineProps<{
    total: number
    page: number
    pageSize: number
    /** 每页条数选项（默认与后端 page_size 上限一致）。 */
    pageSizes?: number[]
    /** 是否禁用（例如加载中）。 */
    disabled?: boolean
  }>(),
  {
    pageSizes: () => [...PAGE_SIZE_OPTIONS],
    disabled: false,
  },
)

const emit = defineEmits<{
  (event: 'update:page', value: number): void
  (event: 'update:pageSize', value: number): void
  /** 页码或每页条数变化后触发：父组件据此重新拉取数据。 */
  (event: 'change'): void
}>()

/** 页码变化：向上同步并通知刷新。 */
function onCurrentChange(value: number): void {
  emit('update:page', value)
  emit('change')
}

/** 每页条数变化：回到第 1 页（否则当前记录会跳到别处），并通知刷新。 */
function onSizeChange(value: number): void {
  emit('update:pageSize', value)
  emit('update:page', 1)
  emit('change')
}
</script>

<template>
  <el-pagination
    :current-page="props.page"
    :page-size="props.pageSize"
    :page-sizes="props.pageSizes"
    :total="props.total"
    :disabled="props.disabled"
    layout="total, sizes, prev, pager, next, jumper"
    background
    class="list-pagination"
    @current-change="onCurrentChange"
    @size-change="onSizeChange"
  />
</template>

<style scoped>
.list-pagination {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
