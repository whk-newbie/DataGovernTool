<script setup lang="ts">
/**
 * 字典管理（25 §3.6 `/system/dicts`；02 §4.6 字典）。
 *
 * 只读：字典列表（含条目数）+ 条目明细抽屉（父级/排序/启用状态）。
 * 字典与条目的编辑属后续实现（后端接口待补）。
 */
import { Refresh, Search, View } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { onMounted, reactive, ref } from 'vue'

import {
  listDictionaries,
  listDictionaryEntries,
  type SystemDictionary,
  type SystemDictionaryEntry,
} from '@/api/systemManage'
import type { ApiError } from '@/types/api'

const dicts = ref<SystemDictionary[]>([])
const loading = ref(false)
const keyword = ref('')

const drawer = reactive({ visible: false, dict: null as SystemDictionary | null })
const entries = ref<SystemDictionaryEntry[]>([])
const entriesLoading = ref(false)

/** 加载字典列表。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listDictionaries(keyword.value)
    dicts.value = result.items ?? []
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 打开条目抽屉。 */
async function openEntries(dict: SystemDictionary): Promise<void> {
  drawer.dict = dict
  drawer.visible = true
  entriesLoading.value = true
  try {
    const result = await listDictionaryEntries(dict.dictionary_id)
    entries.value = result.items ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    entriesLoading.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="dicts">
    <el-card shadow="never">
      <template #header>
        <div class="dicts__header">
          <span>字典管理（{{ dicts.length }}）</span>
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
        </div>
      </template>

      <el-form :inline="true" @submit.prevent="load">
        <el-form-item label="关键字">
          <el-input
            v-model="keyword"
            clearable
            placeholder="字典编码 / 名称"
            style="width: 220px"
          />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" :icon="Search" :loading="loading" @click="load">查询</el-button>
        </el-form-item>
      </el-form>

      <el-empty
        v-if="!loading && dicts.length === 0"
        description="当前租户暂无字典数据（字典随规则包导入或后续编辑功能产生）"
      />
      <el-table v-else v-loading="loading" :data="dicts" stripe>
        <el-table-column prop="dict_code" label="字典编码" min-width="180" />
        <el-table-column prop="dict_name" label="名称" min-width="160" />
        <el-table-column prop="dict_type" label="类型" width="120" />
        <el-table-column prop="version" label="版本" width="100" />
        <el-table-column prop="entry_count" label="条目数" width="90" />
        <el-table-column prop="description" label="说明" min-width="200" />
        <el-table-column label="操作" width="100" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" :icon="View" @click="openEntries(row)"
              >查看条目</el-button
            >
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <el-drawer
      v-model="drawer.visible"
      :title="`字典条目 · ${drawer.dict?.dict_name ?? ''}`"
      size="50%"
    >
      <el-table v-loading="entriesLoading" :data="entries" size="small" stripe>
        <el-table-column prop="entry_code" label="编码" min-width="140" />
        <el-table-column prop="entry_label" label="显示名" min-width="140" />
        <el-table-column prop="entry_value" label="值" min-width="120" />
        <el-table-column prop="parent_code" label="父级" width="120" />
        <el-table-column prop="sort_order" label="排序" width="80" />
        <el-table-column label="启用" width="80">
          <template #default="{ row }">
            <el-tag :type="row.is_enabled ? 'success' : 'info'" size="small" effect="plain">
              {{ row.is_enabled ? '是' : '否' }}
            </el-tag>
          </template>
        </el-table-column>
      </el-table>
    </el-drawer>
  </div>
</template>

<style scoped>
.dicts__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
</style>
