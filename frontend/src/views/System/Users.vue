<script setup lang="ts">
/**
 * 用户管理（25 §3.6 `/system/users`；19 §六）。
 *
 * 能力：按关键字/启停状态检索、角色与机构范围展示、启停用户（平台管理员账号不可停用，后端 409 兜底）。
 * 未实现：用户创建/编辑与机构范围分配（后端接口待补，页面标注）。
 */
import { Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { onMounted, reactive, ref } from 'vue'

import { listUsers, updateUserStatus, type SystemUser } from '@/api/systemManage'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'

const users = ref<SystemUser[]>([])
const total = ref(0)
const loading = ref(false)
const filters = reactive({
  keyword: '',
  isActive: undefined as boolean | undefined,
  page: 1,
  pageSize: 20,
})

/** 加载用户列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    filters.page = 1
  }
  loading.value = true
  try {
    const result = await listUsers({
      keyword: filters.keyword || undefined,
      is_active: filters.isActive,
      page: filters.page,
      page_size: filters.pageSize,
    })
    users.value = result.items ?? []
    total.value = result.total ?? 0
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 切换启停状态（停用需二次确认）。 */
async function toggleActive(user: SystemUser): Promise<void> {
  const next = !user.is_active
  if (!next) {
    try {
      await ElMessageBox.confirm(`停用「${user.username}」后该账号将无法登录，确认？`, '停用用户', {
        type: 'warning',
      })
    } catch {
      return
    }
  }
  try {
    await updateUserStatus(user.user_id, next)
    ElMessage.success(next ? '已启用' : '已停用')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

onMounted(() => load())
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="users__header">
        <span>用户管理（{{ total }}）</span>
        <el-button size="small" :icon="Refresh" :loading="loading" @click="load()">刷新</el-button>
      </div>
    </template>

    <el-alert
      type="info"
      :closable="false"
      show-icon
      class="users__notice"
      title="当前支持检索与启停；用户创建/编辑与机构范围分配属后续实现（后端接口待补）"
    />

    <el-form :inline="true" @submit.prevent="load(true)">
      <el-form-item label="关键字">
        <el-input
          v-model="filters.keyword"
          clearable
          placeholder="用户名 / 姓名 / 邮箱"
          style="width: 220px"
        />
      </el-form-item>
      <el-form-item label="状态">
        <el-select v-model="filters.isActive" clearable placeholder="全部" style="width: 130px">
          <el-option label="启用" :value="true" />
          <el-option label="停用" :value="false" />
        </el-select>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :icon="Search" :loading="loading" @click="load(true)"
          >查询</el-button
        >
      </el-form-item>
    </el-form>

    <el-table v-loading="loading" :data="users" stripe>
      <el-table-column prop="username" label="用户名" min-width="140" />
      <el-table-column prop="full_name" label="姓名" min-width="120" />
      <el-table-column prop="email" label="邮箱" min-width="180" />
      <el-table-column label="角色" min-width="180">
        <template #default="{ row }">
          <el-tag
            v-for="role in row.roles"
            :key="role"
            size="small"
            effect="plain"
            class="users__tag"
            >{{ role }}</el-tag
          >
          <span v-if="!row.roles?.length">-</span>
        </template>
      </el-table-column>
      <el-table-column label="机构范围" min-width="140">
        <template #default="{ row }">
          {{
            row.org_unit_scope_ids?.length ? row.org_unit_scope_ids.join(', ') : '全租户 / 未限制'
          }}
        </template>
      </el-table-column>
      <el-table-column prop="tenant_code" label="租户" width="100" />
      <el-table-column label="平台管理员" width="110">
        <template #default="{ row }">
          <el-tag v-if="row.is_platform_admin" type="danger" size="small" effect="plain"
            >平台</el-tag
          >
          <span v-else>-</span>
        </template>
      </el-table-column>
      <el-table-column label="最近登录" width="180">
        <template #default="{ row }">{{ formatDateTime(row.last_login_at) }}</template>
      </el-table-column>
      <el-table-column label="状态" width="100">
        <template #default="{ row }">
          <el-tag :type="row.is_active ? 'success' : 'info'" size="small" effect="plain">
            {{ row.is_active ? '启用' : '停用' }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="100" fixed="right">
        <template #default="{ row }">
          <el-button
            link
            :type="row.is_active ? 'danger' : 'success'"
            size="small"
            @click="toggleActive(row)"
          >
            {{ row.is_active ? '停用' : '启用' }}
          </el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-pagination
      v-model:current-page="filters.page"
      :page-size="filters.pageSize"
      :total="total"
      layout="total, prev, pager, next"
      class="users__pager"
      @current-change="load()"
    />
  </el-card>
</template>

<style scoped>
.users__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.users__notice {
  margin-bottom: 12px;
}

.users__tag {
  margin-right: 4px;
}

.users__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
