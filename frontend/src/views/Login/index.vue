<script setup lang="ts">
/**
 * 登录页（25-frontend-page-map.md §3.1、14 §4.9）。
 *
 * 行为：
 *   1. 提交 POST /api/v1/auth/login，成功后把令牌与画像写入 auth store；
 *   2. 按 query.redirect 回跳原目标页（无则去工作台）；
 *   3. 失败时展示后端 message 与 trace_id（便于对日志排障），密码框清空而不清用户名。
 */
import { Lock, User } from '@element-plus/icons-vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import type { ApiError } from '@/types/api'
import { useAuthStore } from '@/stores/auth'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const formRef = ref<FormInstance>()
const loading = ref(false)
const errorMessage = ref('')

const form = reactive({
  username: '',
  password: '',
})

const rules: FormRules = {
  username: [{ required: true, message: '请输入用户名', trigger: 'blur' }],
  password: [{ required: true, message: '请输入密码', trigger: 'blur' }],
}

/** 提交登录。 */
async function handleSubmit(): Promise<void> {
  const valid = await formRef.value?.validate().catch(() => false)
  if (!valid) {
    return
  }
  loading.value = true
  errorMessage.value = ''
  try {
    await authStore.login(form.username, form.password)
    ElMessage.success('登录成功')
    const redirect = route.query.redirect
    await router.push(typeof redirect === 'string' && redirect ? redirect : '/dashboard')
  } catch (error) {
    const apiError = error as ApiError
    errorMessage.value = `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`
    form.password = ''
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="login-page">
    <el-card class="login-card" shadow="always">
      <h1 class="login-card__title">RPA 数据治理平台</h1>
      <p class="login-card__subtitle">请使用平台账号登录</p>

      <el-alert
        v-if="errorMessage"
        :title="errorMessage"
        type="error"
        :closable="false"
        class="login-card__alert"
      />

      <el-form
        ref="formRef"
        :model="form"
        :rules="rules"
        label-position="top"
        @submit.prevent="handleSubmit"
      >
        <el-form-item label="用户名" prop="username">
          <el-input
            v-model="form.username"
            :prefix-icon="User"
            placeholder="用户名"
            autocomplete="username"
          />
        </el-form-item>
        <el-form-item label="密码" prop="password">
          <el-input
            v-model="form.password"
            :prefix-icon="Lock"
            type="password"
            show-password
            placeholder="密码"
            autocomplete="current-password"
            @keyup.enter="handleSubmit"
          />
        </el-form-item>
        <el-button
          type="primary"
          class="login-card__submit"
          :loading="loading"
          native-type="submit"
        >
          登录
        </el-button>
      </el-form>
    </el-card>
  </div>
</template>

<style scoped>
.login-page {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100vh;
  background: linear-gradient(135deg, #1f2d3d 0%, #2c4562 100%);
}

.login-card {
  width: 380px;
  padding: 8px 12px;
}

.login-card__title {
  margin: 0 0 4px;
  font-size: 20px;
  font-weight: 600;
  text-align: center;
}

.login-card__subtitle {
  margin: 0 0 20px;
  color: var(--el-text-color-secondary);
  font-size: 13px;
  text-align: center;
}

.login-card__alert {
  margin-bottom: 16px;
}

.login-card__submit {
  width: 100%;
}
</style>
