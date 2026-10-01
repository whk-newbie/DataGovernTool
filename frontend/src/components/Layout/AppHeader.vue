<script setup lang="ts">
/**
 * 顶部栏：面包屑 + 依赖就绪指示灯 + 用户菜单（个人中心 / 登出）。
 *
 * 就绪指示灯复用后端 /readyz（24 §七）：依赖异常时红标提示，但不打断页面使用。
 */
import { ArrowDown } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { fetchReadiness } from '@/api/system'
import { listTenants, type TenantItem } from '@/api/system'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const tenantStore = useTenantStore()

/**
 * 目标租户选择（19 §4.4）：平台管理员跨租户操作时必须先选目标租户，
 * 否则租户级接口会返回"请先选择目标租户"；选择结果由 tenant store 持久化并随请求带上。
 */
const tenantOptions = ref<Array<{ label: string; value: number }>>([])

/** 载入可选租户（仅平台管理员需要）。 */
async function loadTenants(): Promise<void> {
  if (!authStore.isPlatformAdmin) {
    return
  }
  try {
    const page = await listTenants({ page: 1, page_size: 100 })
    tenantOptions.value = (page.items ?? []).map((item: TenantItem) => ({
      label: `${item.tenant_name || item.tenant_code}（#${item.tenant_id}）`,
      value: item.tenant_id,
    }))
    const matched = tenantOptions.value.find((item) => item.value === tenantStore.targetTenantId)
    if (matched) {
      tenantStore.setTarget(matched.value, matched.label)
    }
  } catch {
    tenantOptions.value = []
  }
}

/** 切换目标租户：刷新当前页数据，让列表立刻按新租户呈现。 */
function onTenantChange(value: number): void {
  const matched = tenantOptions.value.find((item) => item.value === value)
  tenantStore.setTarget(value, matched?.label ?? '')
  ElMessage.success(`已切换到租户 ${matched?.label ?? value}`)
  void router.replace({ query: { ...route.query } })
  window.location.reload()
}

/** 后端就绪状态：ok 表示全部依赖可用。 */
const readyState = ref<'unknown' | 'ok' | 'degraded'>('unknown')

/** 探测后端就绪状态；失败不打断页面，仅置为降级态。 */
async function refreshReadiness(): Promise<void> {
  try {
    const report = await fetchReadiness()
    readyState.value = report.status === 'ready' ? 'ok' : 'degraded'
  } catch {
    readyState.value = 'degraded'
  }
}

/** 登出：清会话后回登录页（后端吊销失败不阻塞）。 */
async function handleLogout(): Promise<void> {
  await authStore.logout()
  ElMessage.success('已退出登录')
  await router.push({ path: '/login' })
}

onMounted(() => {
  void refreshReadiness()
  void loadTenants()
})
</script>

<template>
  <div class="app-header">
    <el-breadcrumb separator="/">
      <el-breadcrumb-item>首页</el-breadcrumb-item>
      <el-breadcrumb-item>{{ route.meta.title ?? '未命名页面' }}</el-breadcrumb-item>
    </el-breadcrumb>

    <div class="app-header__right">
      <el-tag v-if="readyState === 'ok'" type="success" effect="plain" size="small"
        >依赖就绪</el-tag
      >
      <el-tag v-else-if="readyState === 'degraded'" type="danger" effect="plain" size="small">
        依赖异常
      </el-tag>
      <el-tag v-else type="info" effect="plain" size="small">检测中</el-tag>

      <el-select
        v-if="authStore.isPlatformAdmin"
        :model-value="tenantStore.targetTenantId"
        placeholder="选择目标租户"
        size="small"
        filterable
        style="width: 200px"
        @change="onTenantChange"
      >
        <el-option
          v-for="item in tenantOptions"
          :key="item.value"
          :label="item.label"
          :value="item.value"
        />
      </el-select>
      <el-tag
        v-if="authStore.isPlatformAdmin && !tenantStore.hasTarget"
        type="warning"
        effect="plain"
        size="small"
      >
        未选租户：租户级操作会被拒绝
      </el-tag>
      <el-tag v-if="authStore.tenant" type="info" effect="plain" size="small">
        {{ authStore.tenant.display_name || authStore.tenant.name }}
      </el-tag>

      <el-dropdown>
        <span class="app-header__user">
          {{ authStore.displayName || '未登录' }}
          <el-icon><ArrowDown /></el-icon>
        </span>
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item @click="router.push('/profile')">个人中心</el-dropdown-item>
            <el-dropdown-item divided @click="handleLogout">退出登录</el-dropdown-item>
          </el-dropdown-menu>
        </template>
      </el-dropdown>
    </div>
  </div>
</template>

<style scoped>
.app-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  height: 56px;
  padding: 0 20px;
}

.app-header__right {
  display: flex;
  align-items: center;
  gap: 12px;
}

.app-header__user {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--el-text-color-regular);
  font-size: 14px;
  cursor: pointer;
  outline: none;
}
</style>
