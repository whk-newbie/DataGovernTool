<script setup lang="ts">
/**
 * 角色与权限（25 §3.6 `/system/roles`；19 §五/§六）。
 *
 * 能力：角色列表（含权限点数与绑定用户数）、按分组的权限点勾选授权，
 * 保存前用 `diffPermissions` 预览新增/移除项；平台级角色仅平台管理员可改（后端强校验）。
 */
import { Delete, Edit, Plus, Refresh } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  createRole,
  deleteRole,
  listPermissions,
  updateRole,
  listRoles,
  updateRolePermissions,
  type SystemPermission,
  type SystemRole,
} from '@/api/systemManage'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import {
  diffPermissions,
  filterPermissionGroups,
  groupPermissions,
  permissionLabel,
} from '@/views/System/manage'

const authStore = useAuthStore()

const roles = ref<SystemRole[]>([])
const permissions = ref<SystemPermission[]>([])
const loading = ref(false)

/** 授权对话框。 */
const dialog = reactive({
  visible: false,
  saving: false,
  role: null as SystemRole | null,
  selected: [] as string[],
})

/** 权限点分组（渲染 checkbox 组）。 */
const allGroups = computed(() => groupPermissions(permissions.value))
/** 权限点搜索关键字（65 项平铺难找；匹配中文名/code/说明，不改变已勾选状态）。 */
const permissionKeyword = ref('')
const groups = computed(() => filterPermissionGroups(allGroups.value, permissionKeyword.value))
/** 已勾选权限的中文名（保存前确认用，避免只看到编码）。 */
const selectedLabels = computed(() =>
  permissions.value
    .filter((item) => dialog.selected.includes(item.code))
    .map((item) => permissionLabel(item)),
)

/** 保存前差异预览。 */
const diff = computed(() => diffPermissions(dialog.role?.permissions ?? [], dialog.selected))

/** 加载角色与权限点目录。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const [roleResult, permissionResult] = await Promise.all([listRoles(), listPermissions()])
    roles.value = roleResult.items ?? []
    permissions.value = permissionResult.items ?? []
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 打开授权对话框。 */
function openGrant(role: SystemRole): void {
  if (role.tenant_id === undefined && !authStore.isPlatformAdmin) {
    ElMessage.warning('平台级角色仅平台管理员可修改')
    return
  }
  dialog.role = role
  dialog.selected = [...role.permissions]
  dialog.visible = true
}

/** 全选/清空某分组。 */
function toggleGroup(groupCodes: string[], checked: boolean): void {
  const current = new Set(dialog.selected)
  for (const code of groupCodes) {
    if (checked) {
      current.add(code)
    } else {
      current.delete(code)
    }
  }
  dialog.selected = [...current]
}

/** 保存授权（替换式，写审计）。 */
async function saveGrant(): Promise<void> {
  if (!dialog.role) {
    return
  }
  const changes = diff.value
  const message =
    `将把「${dialog.role.name}」的权限替换为 ${dialog.selected.length} 项：` +
    `新增 ${changes.added.length}、移除 ${changes.removed.length}。确认提交？`
  try {
    await ElMessageBox.confirm(message, '确认授权变更', { type: 'warning' })
  } catch {
    return
  }
  dialog.saving = true
  try {
    const result = await updateRolePermissions(dialog.role.role_id, dialog.selected)
    ElMessage.success(`已更新（${result.permission_count} 项权限）`)
    dialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/**
 * 新建 / 编辑自定义角色（业务方需求：支持新增角色 + 自定义权限）。
 *
 * 内置角色（is_system）只允许"配置权限"，不允许改名或删除——它们是权限模型基线。
 */
const roleDialog = reactive({ visible: false, saving: false, editingID: 0 })
const roleForm = reactive({ code: '', name: '', description: '' })

/** 打开新建对话框（新建时可顺带勾选初始权限，也可建完再配）。 */
function openCreateRole(): void {
  Object.assign(roleForm, { code: '', name: '', description: '' })
  roleDialog.editingID = 0
  roleDialog.visible = true
}

/** 打开编辑对话框（仅自定义角色）。 */
function openEditRole(row: SystemRole): void {
  Object.assign(roleForm, { code: row.code, name: row.name, description: row.description ?? '' })
  roleDialog.editingID = row.role_id
  roleDialog.visible = true
}

/** 保存角色（新建 / 改名）。 */
async function saveRole(): Promise<void> {
  if (!roleForm.name.trim()) {
    ElMessage.warning('角色名称必填')
    return
  }
  if (!roleDialog.editingID && !roleForm.code.trim()) {
    ElMessage.warning('角色编码必填（如 qc_data_reviewer；创建后不可修改）')
    return
  }
  roleDialog.saving = true
  try {
    if (roleDialog.editingID) {
      await updateRole(roleDialog.editingID, {
        name: roleForm.name.trim(),
        description: roleForm.description.trim(),
      })
      ElMessage.success('角色已更新')
    } else {
      const created = await createRole({
        code: roleForm.code.trim(),
        name: roleForm.name.trim(),
        description: roleForm.description.trim() || undefined,
      })
      ElMessage.success(`角色已新建：${created.name}（可继续「配置权限」）`)
    }
    roleDialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    roleDialog.saving = false
  }
}

/** 删除自定义角色（系统角色/被引用角色会被后端拒绝并说明原因）。 */
async function removeRole(row: SystemRole): Promise<void> {
  try {
    await ElMessageBox.confirm(
      `确认删除角色「${row.name}」？系统内置角色与仍被用户使用的角色不允许删除。`,
      '删除确认',
      { type: 'warning' },
    )
  } catch {
    return
  }
  try {
    await deleteRole(row.role_id)
    ElMessage.success('角色已删除')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

onMounted(load)
</script>

<template>
  <div class="roles">
    <el-card shadow="never">
      <template #header>
        <div class="roles__header">
          <span>角色与权限（{{ roles.length }}）</span>
          <el-button size="small" type="primary" plain :icon="Plus" @click="openCreateRole"
            >新建角色</el-button
          >
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
        </div>

        <!-- 新建 / 编辑角色 -->
        <el-dialog
          v-model="roleDialog.visible"
          :title="roleDialog.editingID ? '编辑角色' : '新建角色'"
          width="520px"
        >
          <el-form label-width="100px" size="small">
            <el-form-item label="角色编码" required>
              <el-input
                v-model="roleForm.code"
                :disabled="Boolean(roleDialog.editingID)"
                placeholder="如 qc_data_reviewer"
              />
              <div class="roles__hint">
                只能小写字母、数字与下划线，且以字母开头；<strong>创建后不可修改</strong>
                （权限与审计都按编码关联）。
              </div>
            </el-form-item>
            <el-form-item label="角色名称" required>
              <el-input v-model="roleForm.name" placeholder="如 质控数据复核员" />
            </el-form-item>
            <el-form-item label="说明">
              <el-input
                v-model="roleForm.description"
                type="textarea"
                :rows="2"
                placeholder="可选"
              />
            </el-form-item>
          </el-form>
          <div class="roles__hint">
            权限在保存后通过列表行的「配置权限」勾选（也可新建后立刻配置）。
          </div>
          <template #footer>
            <el-button size="small" @click="roleDialog.visible = false">取消</el-button>
            <el-button size="small" type="primary" :loading="roleDialog.saving" @click="saveRole"
              >保存</el-button
            >
          </template>
        </el-dialog>
      </template>

      <el-table v-loading="loading" :data="roles" stripe>
        <el-table-column prop="code" label="角色编码" min-width="160" />
        <el-table-column prop="name" label="角色名" min-width="140" />
        <el-table-column label="级别" width="100">
          <template #default="{ row }">
            <el-tag
              :type="row.tenant_id === undefined ? 'danger' : 'primary'"
              size="small"
              effect="plain"
            >
              {{ row.tenant_id === undefined ? '平台级' : '租户级' }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="description" label="说明" min-width="180" />
        <el-table-column prop="user_count" label="用户数" width="90" />
        <el-table-column label="权限点" width="100">
          <template #default="{ row }">{{ row.permissions?.length ?? 0 }}</template>
        </el-table-column>
        <el-table-column label="操作" width="110" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" @click="openGrant(row)">配置权限</el-button>
            <el-button
              v-if="!row.is_system"
              link
              type="primary"
              size="small"
              :icon="Edit"
              @click="openEditRole(row)"
              >改名</el-button
            >
            <el-button
              v-if="!row.is_system"
              link
              type="danger"
              size="small"
              :icon="Delete"
              @click="removeRole(row)"
              >删除</el-button
            >
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <el-dialog
      v-model="dialog.visible"
      :title="`配置权限 · ${dialog.role?.name ?? ''}`"
      width="760px"
    >
      <el-alert
        :type="diff.added.length || diff.removed.length ? 'warning' : 'info'"
        :closable="false"
        show-icon
        class="roles__notice"
        :title="`已选 ${dialog.selected.length} 项；本次新增 ${diff.added.length} 项、移除 ${diff.removed.length} 项（保存为替换式，写审计）`"
      />

      <el-input
        v-model="permissionKeyword"
        class="roles__search"
        clearable
        placeholder="搜索权限（中文名 / code / 说明），例如：规则发布、qc_rule:publish"
      />

      <div class="roles__groups">
        <div v-for="group in groups" :key="group.group" class="roles__group">
          <div class="roles__group-head">
            <span class="roles__group-name">{{ group.label }}</span>
            <span class="roles__group-code">{{ group.group }}</span>
            <el-button
              link
              type="primary"
              size="small"
              @click="
                toggleGroup(
                  group.items.map((item) => item.code),
                  true,
                )
              "
            >
              全选
            </el-button>
            <el-button
              link
              size="small"
              @click="
                toggleGroup(
                  group.items.map((item) => item.code),
                  false,
                )
              "
              >清空</el-button
            >
          </div>
          <el-checkbox-group v-model="dialog.selected">
            <el-checkbox v-for="item in group.items" :key="item.code" :value="item.code">
              <span class="roles__perm-name" :title="item.description || item.code">
                {{ permissionLabel(item) }}
              </span>
              <span class="roles__perm-code">{{ item.code }}</span>
            </el-checkbox>
          </el-checkbox-group>
        </div>
        <el-empty
          v-if="groups.length === 0"
          description="没有匹配的权限点，换个关键字试试（可搜中文名或 code）"
          :image-size="60"
        />
      </div>

      <div v-if="selectedLabels.length" class="roles__selected">
        <span class="roles__selected-title">已选权限（{{ selectedLabels.length }}）：</span>
        <el-tag
          v-for="label in selectedLabels"
          :key="label"
          size="small"
          type="info"
          effect="plain"
        >
          {{ label }}
        </el-tag>
      </div>

      <template #footer>
        <el-button @click="dialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="dialog.saving" @click="saveGrant">保存授权</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.roles__hint {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  margin-top: 4px;
}

.roles__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.roles__notice {
  margin-bottom: 12px;
}

.roles__groups {
  max-height: 420px;
  overflow-y: auto;
}

.roles__group {
  margin-bottom: 12px;
  padding-bottom: 8px;
  border-bottom: 1px dashed var(--el-border-color-lighter);
}

.roles__group-head {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 4px;
}

.roles__group-name {
  font-weight: 600;
  font-size: 13px;
}

/* 分组机器码：弱化显示，仅供排障/对照后端 code 使用 */
.roles__group-code {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  font-family: var(--el-font-family-mono, monospace);
}

.roles__search {
  margin-bottom: 10px;
}

/* 权限项：中文名（可读）+ code（可追溯，弱化） */
.roles__perm-name {
  margin-right: 6px;
}

.roles__perm-code {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  font-family: var(--el-font-family-mono, monospace);
}

.roles__selected {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 10px;
  padding-top: 8px;
  border-top: 1px dashed var(--el-border-color-lighter);
}

.roles__selected-title {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}
</style>
