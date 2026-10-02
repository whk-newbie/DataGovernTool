<script setup lang="ts">
/**
 * 规则模板类别（25 §三；迁移 000022）。
 *
 * 为什么要有这一页：模板的"类别"此前是**自由文本**，会出现"居民档案 / 居民健康档案"
 * 这类同义异写，导致筛选与统计对不上。改为可管理的类别字典后，模板的类别从下拉选择。
 */
import { Delete, Edit, Plus, Refresh } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  createTemplateCategory,
  deleteTemplateCategory,
  listTemplateCategories,
  updateTemplateCategory,
  type QcTemplateCategory,
  type SaveTemplateCategoryInput,
} from '@/api/qcConfig'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'

const authStore = useAuthStore()
const canEdit = computed(() => authStore.hasPermission('qc_template:edit'))

const loading = ref(false)
const rows = ref<QcTemplateCategory[]>([])

const dialog = reactive({ visible: false, saving: false, editingID: 0 })
const form = reactive({ code: '', name: '', description: '', sortOrder: 0, isEnabled: true })

/** 载入类别（管理页需看到停用项，故 enabledOnly=false）。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listTemplateCategories(false)
    rows.value = result.items ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 打开新建对话框。 */
function openCreate(): void {
  Object.assign(form, {
    code: '',
    name: '',
    description: '',
    sortOrder: rows.value.length,
    isEnabled: true,
  })
  dialog.editingID = 0
  dialog.visible = true
}

/** 打开编辑对话框。 */
function openEdit(row: QcTemplateCategory): void {
  Object.assign(form, {
    code: row.code,
    name: row.name,
    description: row.description ?? '',
    sortOrder: row.sort_order,
    isEnabled: row.is_enabled,
  })
  dialog.editingID = row.category_id
  dialog.visible = true
}

/** 保存（新建或更新）。 */
async function save(): Promise<void> {
  if (!form.name.trim()) {
    ElMessage.warning('类别名称必填')
    return
  }
  const payload: SaveTemplateCategoryInput = {
    name: form.name.trim(),
    description: form.description.trim() || undefined,
    sort_order: form.sortOrder,
    is_enabled: form.isEnabled,
  }
  if (!dialog.editingID && form.code.trim()) {
    payload.code = form.code.trim()
  }
  dialog.saving = true
  try {
    if (dialog.editingID) {
      await updateTemplateCategory(dialog.editingID, payload)
      ElMessage.success('类别已更新')
    } else {
      const created = await createTemplateCategory(payload)
      ElMessage.success(`类别已新建：${created.code}`)
    }
    dialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/** 删除类别（被模板引用时后端会拒绝并说明原因）。 */
async function remove(row: QcTemplateCategory): Promise<void> {
  try {
    await ElMessageBox.confirm(
      `确认删除类别「${row.name}」？若仍有模板在使用该类别，删除会被拒绝。`,
      '删除确认',
      { type: 'warning' },
    )
  } catch {
    return
  }
  try {
    await deleteTemplateCategory(row.category_id)
    ElMessage.success('类别已删除')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

onMounted(load)
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="cat__header">
        <span>模板类别（{{ rows.length }}）</span>
        <div class="cat__actions">
          <el-button
            size="small"
            type="primary"
            plain
            :icon="Plus"
            :disabled="!canEdit"
            @click="openCreate"
            >新建类别</el-button
          >
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load()"
            >刷新</el-button
          >
        </div>
      </div>
    </template>

    <el-table v-loading="loading" :data="rows" size="small" border empty-text="暂无类别">
      <el-table-column prop="code" label="类别编码" width="140" />
      <el-table-column prop="name" label="类别名称" min-width="180" />
      <el-table-column prop="description" label="说明" min-width="220" />
      <el-table-column prop="sort_order" label="排序" width="90" />
      <el-table-column label="启用" width="90">
        <template #default="{ row }">
          <el-tag :type="row.is_enabled ? 'success' : 'info'" effect="plain" size="small">
            {{ row.is_enabled ? '已启用' : '已停用' }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="150" fixed="right">
        <template #default="{ row }">
          <el-button
            link
            type="primary"
            size="small"
            :icon="Edit"
            :disabled="!canEdit"
            @click="openEdit(row)"
            >编辑</el-button
          >
          <el-button
            link
            type="danger"
            size="small"
            :icon="Delete"
            :disabled="!canEdit"
            @click="remove(row)"
            >删除</el-button
          >
        </template>
      </el-table-column>
    </el-table>

    <el-dialog
      v-model="dialog.visible"
      :title="dialog.editingID ? '编辑类别' : '新建类别'"
      width="520px"
    >
      <el-form label-width="100px" size="small">
        <el-form-item label="类别名称" required>
          <el-input v-model="form.name" placeholder="如 居民健康档案" />
        </el-form-item>
        <el-form-item label="类别编码">
          <el-input
            v-model="form.code"
            :disabled="Boolean(dialog.editingID)"
            placeholder="留空由系统生成（CAT001）"
          />
          <div v-if="dialog.editingID" class="cat__hint">
            编码用于导入导出稳定引用，创建后不可修改。
          </div>
        </el-form-item>
        <el-form-item label="说明">
          <el-input v-model="form.description" type="textarea" :rows="2" placeholder="可选" />
        </el-form-item>
        <el-form-item label="排序">
          <el-input-number v-model="form.sortOrder" :min="0" :step="1" />
        </el-form-item>
        <el-form-item label="启用">
          <el-switch v-model="form.isEnabled" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button size="small" @click="dialog.visible = false">取消</el-button>
        <el-button size="small" type="primary" :loading="dialog.saving" @click="save"
          >保存</el-button
        >
      </template>
    </el-dialog>
  </el-card>
</template>

<style scoped>
.cat__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.cat__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.cat__hint {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  margin-top: 4px;
}
</style>
